package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nugweb/vitawatt/internal/driver"
	"github.com/nugweb/vitawatt/internal/events"
	"github.com/nugweb/vitawatt/internal/metric"
)

// TestSavedThresholdsProduceTheRightTelegramMessages drives the real engine
// with the threshold values saved on the solar instance and prints what the
// Indonesian chat would receive for each crossing.
func TestSavedThresholdsProduceTheRightTelegramMessages(t *testing.T) {
	start := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	type step struct {
		name string
		bms  map[metric.ID]float64
		inv  map[metric.ID]float64
		want string // event code expected after the stable period, "" for none
		sent bool   // whether Telegram should carry it
	}
	ok := func() map[metric.ID]float64 {
		return map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSVoltage: 26.2, metric.BMSCellDelta: 0.005, metric.BMSTempMOSFET: 30, metric.BMSPower: 0}
	}
	with := func(id metric.ID, v float64) map[metric.ID]float64 { m := ok(); m[id] = v; return m }
	steps := []step{
		{name: "SOC 25 (not below the limit)", bms: with(metric.BMSSOC, 25), want: ""},
		{name: "SOC 24", bms: with(metric.BMSSOC, 24), want: events.CodeBatteryLow, sent: true},
		{name: "voltage 23.6 (not below)", bms: with(metric.BMSVoltage, 23.6), want: ""},
		{name: "voltage 23.5", bms: with(metric.BMSVoltage, 23.5), want: events.CodeBatteryCritical, sent: true},
		{name: "cell delta 99 mV", bms: with(metric.BMSCellDelta, 0.099), want: ""},
		{name: "cell delta 130 mV", bms: with(metric.BMSCellDelta, 0.130), want: events.CodeCellImbalance, sent: true},
		{name: "BMS temp 54", bms: with(metric.BMSTempMOSFET, 54), want: ""},
		{name: "BMS temp 58", bms: with(metric.BMSTempMOSFET, 58), want: events.CodeHighTemp, sent: true},
		{name: "inverter temp 70", bms: ok(), inv: map[metric.ID]float64{metric.InvTemperature: 70}, want: events.CodeHighTemp, sent: true},
		{name: "SOC 98 (full)", bms: with(metric.BMSSOC, 98), want: events.CodeBatteryFull, sent: false},
		{name: "grid lost", bms: ok(), inv: map[metric.ID]float64{metric.GridPresent: 0}, want: events.CodeGridOutage, sent: true},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			h := newBotHarness(t, start, time.UTC, nil)
			ctx := context.Background()
			for k, v := range map[string]string{
				events.SettingSOCLow: "25", events.SettingSOCRecover: "30", events.SettingCellDeltaMV: "100",
				events.SettingStabilizeSeconds: "30", events.SettingInverterTempC: "65", events.SettingBMSTempC: "55",
				events.SettingBatteryCriticalV: "23.6", events.SettingBatteryFullSOC: "98", events.SettingDisconnectedSec: "120",
			} {
				if err := h.db.SetSetting(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			h.pair(1, "id")
			h.api.reset()
			eng := events.NewEngine(h.db, events.Options{Clock: h.clk})
			sub := eng.Events().Subscribe(64)
			defer sub.Cancel()
			feed := func() {
				if st.inv != nil {
					if err := eng.ObserveReading(ctx, driver.Reading{Device: "inv", Source: metric.Inverter, At: h.clk.Now(), Values: st.inv}); err != nil {
						t.Fatal(err)
					}
				}
				if err := eng.ObserveReading(ctx, driver.Reading{Device: "bms", Source: metric.BMS, At: h.clk.Now(), Values: st.bms}); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 9; i++ {
				feed()
				h.clk.Advance(5 * time.Second)
			}
			var got []string
		drain:
			for {
				select {
				case ev := <-sub.C():
					got = append(got, ev.Code)
					if err := h.bot.NotifyEvent(ctx, ev); err != nil {
						t.Fatal(err)
					}
				default:
					break drain
				}
			}
			msgs := h.api.messages()
			if st.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected events %v", got)
				}
				return
			}
			if len(got) != 1 || got[0] != st.want {
				t.Fatalf("events = %v, want [%s]", got, st.want)
			}
			if st.sent != (len(msgs) == 1) {
				t.Fatalf("sent=%v but messages=%d", st.sent, len(msgs))
			}
			for _, m := range msgs {
				t.Logf("TELEGRAM >>> %s", m.text)
			}
		})
	}
}

func TestDataTimeoutAndReturnAreSentOnTelegram(t *testing.T) {
	start := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	h := newBotHarness(t, start, time.UTC, nil)
	ctx := context.Background()
	if err := h.db.SetSetting(ctx, events.SettingDisconnectedSec, "120"); err != nil {
		t.Fatal(err)
	}
	h.pair(1, "id")
	h.api.reset()
	eng := events.NewEngine(h.db, events.Options{Clock: h.clk})
	sub := eng.Events().Subscribe(64)
	defer sub.Cancel()
	reading := func() {
		err := eng.ObserveReading(ctx, driver.Reading{Device: "bms", Source: metric.BMS, At: h.clk.Now(),
			Values: map[metric.ID]float64{metric.BMSSOC: 60, metric.BMSPower: 0}})
		if err != nil {
			t.Fatal(err)
		}
	}
	drain := func() {
		for {
			select {
			case ev := <-sub.C():
				if err := h.bot.NotifyEvent(ctx, ev); err != nil {
					t.Fatal(err)
				}
			default:
				return
			}
		}
	}
	reading()
	for i := 0; i < 5; i++ { // silence just under the limit, then past it and stable
		h.clk.Advance(30 * time.Second)
		if err := eng.Evaluate(ctx, h.clk.Now()); err != nil {
			t.Fatal(err)
		}
		drain()
		if i == 2 && len(h.api.messages()) != 0 {
			t.Fatalf("message before the 120 s limit: %+v", h.api.messages())
		}
	}
	msgs := h.api.messages()
	if len(msgs) != 1 || !strings.Contains(msgs[0].text, "tidak masuk sejak") || !strings.Contains(msgs[0].text, "/status") {
		t.Fatalf("timeout messages = %+v", msgs)
	}
	t.Logf("TELEGRAM >>> %s", msgs[0].text)

	reading()
	h.clk.Advance(40 * time.Second)
	reading()
	drain()
	msgs = h.api.messages()
	if len(msgs) != 2 || !strings.Contains(msgs[1].text, "kembali masuk") {
		t.Fatalf("return messages = %+v", msgs)
	}
	if !strings.Contains(msgs[1].text, "terputus 3 menit") && !strings.Contains(msgs[1].text, "terputus 2 menit") {
		t.Errorf("offline duration should count from the last data: %q", msgs[1].text)
	}
	t.Logf("TELEGRAM >>> %s", msgs[1].text)
}

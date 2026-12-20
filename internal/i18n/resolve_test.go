package i18n

import "testing"

func TestPick(t *testing.T) {
	sup := []string{"en", "id"}
	cases := []struct {
		name                       string
		account, cookie, acceptLng string
		want                       string
	}{
		{"account wins over everything", "id", "en", "en-US,en;q=0.9", "id"},
		{"cookie wins over header", "", "id", "en-US,en;q=0.9", "id"},
		{"header used when nothing else", "", "", "id-ID,id;q=0.9,en;q=0.8", "id"},
		{"header respects q values", "", "", "en;q=0.4, id;q=0.9", "id"},
		{"region and case are ignored", "", "", "ID-id", "id"},
		{"unsupported falls through to next header entry", "", "", "fr-FR,fr;q=0.9,id;q=0.5", "id"},
		{"q=0 is refused", "", "", "id;q=0, en;q=0.1", "en"},
		{"wildcard alone gives fallback", "", "", "*", "en"},
		{"nothing at all gives fallback", "", "", "", "en"},
		{"unsupported account preference is skipped", "fr", "id", "", "id"},
		{"underscore tags are accepted", "id_ID", "", "", "id"},
		{"garbage header gives fallback", "", "", ";;;,,q=", "en"},
	}
	for _, c := range cases {
		if got := Pick(sup, "en", c.account, c.cookie, c.acceptLng); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

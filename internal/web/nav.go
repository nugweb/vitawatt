package web

// NavItem is one entry of the main navigation.
type NavItem struct {
	Key   string // matches Page.Current
	Href  string
	Icon  string
	Label string // already translated
}

// Nav is the role-aware navigation for one page. All is rendered in the
// desktop sidebar; Primary and More build the five-slot phone bar.
type Nav struct {
	All     []NavItem
	Primary []NavItem
	More    []NavItem
}

var mobilePrimaryKeys = map[string]bool{
	"home":    true,
	"history": true,
	"battery": true,
	"events":  true,
}

func buildNav(items []NavItem) Nav {
	n := Nav{All: items}
	for _, item := range items {
		if mobilePrimaryKeys[item.Key] {
			n.Primary = append(n.Primary, item)
		} else {
			n.More = append(n.More, item)
		}
	}
	return n
}

// navItems declares the main navigation. Settings is only offered to admins;
// the server still rejects viewers on every settings route.
func (w *Web) navItems(l i18nLocalizer, admin bool) []NavItem {
	items := []NavItem{
		{Key: "home", Href: "/", Icon: "house", Label: l.T("nav.home")},
		{Key: "history", Href: "/history", Icon: "history", Label: l.T("nav.history")},
		{Key: "battery", Href: "/battery", Icon: "battery-full", Label: l.T("nav.battery")},
		{Key: "inverter", Href: "/inverter", Icon: "gauge", Label: l.T("nav.inverter")},
		{Key: "events", Href: "/events", Icon: "list", Label: l.T("nav.events")},
		{Key: "learn", Href: "/learn", Icon: "book-open", Label: l.T("nav.learn")},
		{Key: "export", Href: "/export", Icon: "download", Label: l.T("nav.export")},
	}
	if admin {
		items = append(items, NavItem{Key: "settings", Href: "/settings", Icon: "settings", Label: l.T("settings.title")})
	}
	items = append(items, NavItem{Key: "account", Href: "/account", Icon: "user", Label: l.T("nav.account")})
	return items
}

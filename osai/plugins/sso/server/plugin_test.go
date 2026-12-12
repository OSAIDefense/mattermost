package main

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/mock"
)

func TestSafeReturn(t *testing.T) {
	api := &plugintest.API{}
	site := "https://chat.example:18443"
	api.On("GetConfig").Return(&model.Config{ServiceSettings: model.ServiceSettings{SiteURL: &site}})
	api.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
	p := &Plugin{cfg: &configuration{ForumOrigin: "https://forum.example:18443", WWWOrigin: "https://www.example:18443"}}
	p.SetAPI(api)

	home := site + "/"
	for in, want := range map[string]string{
		"https://forum.example:18443/post/1?x=y":  "https://forum.example:18443/post/1?x=y",
		"https://WWW.example:18443/":              "https://WWW.example:18443/",
		"https://forum.example/post":              home, // port differs
		"http://forum.example:18443/":             home,
		"https://evil.example/":                   home,
		"https://forum.example:18443@evil.example": home,
		"https://u@forum.example:18443/":          home,
		"//evil.example/":                         home,
		"/public/c/x?page=2":                      site + "/public/c/x?page=2",
		"/\\evil.example":                          home,
		"https://forum.example:18443\\@evil":      home,
		"https://forum.example:18443/\nx":         home,
		"javascript:alert(1)":                     home,
		"":                                        home,
	} {
		if got := p.safeReturn(in); got != want {
			t.Errorf("safeReturn(%q) = %q, want %q", in, got, want)
		}
	}

	if got, want := p.chain("login", "https://forum.example:18443/a?b=c"),
		"https://forum.example:18443/auth/osai/login?return=https%3A%2F%2Fwww.example%3A18443%2Fauth%2Fosai%2Flogin%3Freturn%3Dhttps%253A%252F%252Fforum.example%253A18443%252Fa%253Fb%253Dc"; got != want {
		t.Errorf("chain = %q, want %q", got, want)
	}

	// Rocket.Chat joins: allowed as a return target and appended as the last hop.
	p.cfg.RocketOrigin = "https://rocket.example:18443"
	if got := p.safeReturn("https://rocket.example:18443/home"); got != "https://rocket.example:18443/home" {
		t.Errorf("rocket return = %q", got)
	}
	if got, want := p.chain("logout", "/x"),
		"https://forum.example:18443/auth/osai/logout?return=https%3A%2F%2Fwww.example%3A18443%2Fauth%2Fosai%2Flogout%3Freturn%3Dhttps%253A%252F%252Frocket.example%253A18443%252Fauth%252Fosai%252Flogout%253Freturn%253D%25252Fx"; got != want {
		t.Errorf("rocket chain = %q, want %q", got, want)
	}
}

func TestDisplayName(t *testing.T) {
	for _, c := range []struct{ nick, first, last, want string }{
		{" Nick ", "A", "B", "Nick"}, {"", "Ada", "Lovelace", "ada"}, {" ", "", "", "ada"},
	} {
		if got := DisplayName(&model.User{Username: "ada", Nickname: c.nick, FirstName: c.first, LastName: c.last}); got != c.want {
			t.Errorf("DisplayName = %q, want %q", got, c.want)
		}
	}
}

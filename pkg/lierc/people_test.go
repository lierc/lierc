package lierc

import (
	"slices"
	"testing"
)

// sortedNicks is #name's status nick list, sorted.
func sortedNicks(c *IRCClient, name string) []string {
	nicks := c.NicksWithPrefix(c.Channels[name])
	slices.Sort(nicks)
	return nicks
}

// A NAMES entry under userhost-in-names is mode, nick, then !user@host;
// one without it is just the nick, and both can come in one reply.
func TestNamesWithUserhost(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 353 me = #a :@bob!b@h.example carol")
	nicks := c.Channels["#a"].Nicks
	if string(nicks["bob"]) != "o" {
		t.Errorf("bob's modes %q, want o", nicks["bob"])
	}
	if _, ok := nicks["carol"]; !ok {
		t.Errorf("carol missing: %v", nicks)
	}
	if _, ok := nicks["bob!b@h.example"]; ok {
		t.Error("the userhost was kept in the nick")
	}
	if p := c.people["bob"]; p == nil || p.Userhost != "b@h.example" {
		t.Errorf("bob's person %+v", p)
	}
	got := sortedNicks(c, "#a")
	if !slices.Contains(got, "@bob!b@h.example") || !slices.Contains(got, "carol") {
		t.Errorf("status nicks %q", got)
	}
}

func TestJoinAndMessageRecordUserhost(t *testing.T) {
	c := configClient()
	handle(t, c, ":dave!~d@x JOIN #a")
	if got := sortedNicks(c, "#a"); !slices.Contains(got, "dave!~d@x") {
		t.Errorf("after JOIN: %q", got)
	}
	handle(t, c, ":s 353 me = #a :carol")
	handle(t, c, ":carol!c@y PRIVMSG #a :hi")
	if got := sortedNicks(c, "#a"); !slices.Contains(got, "carol!c@y") {
		t.Errorf("after PRIVMSG: %q", got)
	}
}

// A message from someone we share no channel with records nothing.
func TestMessageFromStrangerNotRecorded(t *testing.T) {
	c := configClient()
	handle(t, c, ":zed!z@q PRIVMSG me :hi")
	if p := c.people["zed"]; p != nil {
		t.Errorf("zed recorded: %+v", p)
	}
}

func TestUserhostFollowsNick(t *testing.T) {
	c := configClient()
	handle(t, c, ":bob!b@h JOIN #a")
	handle(t, c, ":bob!b@h NICK rob")
	if p := c.people["rob"]; p == nil || p.Userhost != "b@h" {
		t.Errorf("rob's person %+v", p)
	}
	if p := c.people["bob"]; p != nil {
		t.Errorf("bob kept: %+v", p)
	}
}

func TestPersonPrunedWhenNoSharedChannel(t *testing.T) {
	// bob is in #a and #key
	c := configClient()
	handle(t, c, ":bob!b@h PRIVMSG #a :hi")
	handle(t, c, ":bob!b@h PART #a")
	if c.people["bob"] == nil {
		t.Fatal("bob dropped while still in #key")
	}
	handle(t, c, ":bob!b@h PART #key")
	if p := c.people["bob"]; p != nil {
		t.Errorf("bob kept after leaving both: %+v", p)
	}

	c = configClient()
	handle(t, c, ":bob!b@h PRIVMSG #a :hi")
	handle(t, c, ":bob!b@h QUIT :x")
	if p := c.people["bob"]; p != nil {
		t.Errorf("bob kept after QUIT: %+v", p)
	}

	c = configClient()
	handle(t, c, ":bob!b@h PRIVMSG #a :hi")
	handle(t, c, ":op!o@h KICK #a bob :out")
	handle(t, c, ":me!u@h PART #key")
	if p := c.people["bob"]; p != nil {
		t.Errorf("bob kept after a kick and our part: %+v", p)
	}

	c = configClient()
	handle(t, c, ":bob!b@h PRIVMSG #a :hi")
	handle(t, c, ":me!u@h PART #a")
	if c.people["bob"] == nil {
		t.Fatal("bob dropped while we still share #key")
	}
	handle(t, c, ":me!u@h PART #key")
	if p := c.people["bob"]; p != nil {
		t.Errorf("bob kept after we left both: %+v", p)
	}
}

func TestOwnPersonNeverPruned(t *testing.T) {
	c := configClient()
	c.personFor("me").Userhost = "u@h"
	handle(t, c, ":me!u@h PART #a")
	handle(t, c, ":me!u@h PART #key")
	if c.people["me"] == nil {
		t.Error("our own entry was pruned")
	}
}

func TestSplitUserhost(t *testing.T) {
	for _, tc := range []struct{ in, nick, uh string }{
		{"bob!b@h", "bob", "b@h"},
		{"bob", "bob", ""},
		{"bob!", "bob", ""},
	} {
		if n, uh := splitUserhost(tc.in); n != tc.nick || uh != tc.uh {
			t.Errorf("splitUserhost(%q) = %q, %q", tc.in, n, uh)
		}
	}
}

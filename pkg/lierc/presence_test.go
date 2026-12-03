package lierc

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func flags(c *IRCClient) map[string]string {
	return c.ClientData().Flags
}

// A 352 (anyone's WHO) gives a person's flags: G away, B bot, r registered;
// H and the channel prefixes aren't kept. It also gives their user@host.
func TestFlagsFromWho(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 352 me #a ~b h.example s bob GBr :0 Bob")
	if got := flags(c)["bob"]; got != "GBr" {
		t.Fatalf("bob's flags %q, want GBr", got)
	}
	if got := c.people["bob"].Userhost; got != "~b@h.example" {
		t.Errorf("bob's userhost %q", got)
	}
	handle(t, c, ":s 352 me #a ~b h.example s bob H@ :0 Bob")
	if got, ok := flags(c)["bob"]; ok {
		t.Errorf("bob here, no flags: got %q", got)
	}
}

// A nick we share no channel with isn't tracked.
func TestFlagsOnlyForKnown(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 352 me * ~x h s stranger G :0 X")
	if _, ok := flags(c)["stranger"]; ok {
		t.Errorf("stranger tracked: %v", flags(c))
	}
}

// away-notify: AWAY with a message is away, a bare AWAY back.
func TestAwayLines(t *testing.T) {
	c := configClient()
	handle(t, c, ":bob!b@h AWAY :lunch")
	if got := flags(c)["bob"]; got != "G" {
		t.Fatalf("after AWAY :lunch, bob %q", got)
	}
	handle(t, c, ":bob!b@h AWAY")
	if got, ok := flags(c)["bob"]; ok {
		t.Errorf("after bare AWAY, bob %q", got)
	}
}

// Our own: 306 now away, 305 back.
func TestOwnAway(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 306 me :You have been marked as being away")
	if got := flags(c)["me"]; got != "G" {
		t.Fatalf("after 306, me %q", got)
	}
	handle(t, c, ":s 305 me :You are no longer marked as being away")
	if got, ok := flags(c)["me"]; ok {
		t.Errorf("after 305, me %q", got)
	}
}

// A NICK keeps away and bot; registered goes, since the new nick may not
// be theirs.
func TestNickKeepsAwayDropsRegistered(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 352 me #a ~b h s bob GBr :0 Bob")
	handle(t, c, ":bob!~b@h NICK bobby")
	got := flags(c)
	if got["bobby"] != "GB" {
		t.Errorf("bobby %q, want GB", got["bobby"])
	}
	if _, ok := got["bob"]; ok {
		t.Errorf("bob still there: %v", got)
	}
}

func TestQuitDropsFlags(t *testing.T) {
	c := configClient()
	handle(t, c, ":bob!b@h AWAY :x")
	handle(t, c, ":bob!b@h QUIT :bye")
	if _, ok := flags(c)["bob"]; ok {
		t.Errorf("bob after QUIT: %v", flags(c))
	}
}

// After our JOIN's NAMES, with away-notify acked, a WHO for the channel:
// once (a later /names doesn't repeat it), and not above 500 members.
func TestWhoAfterNames(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("me", "#a", "#big"))
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.expect(t, "JOIN #a")
	fc.send(":me!u@h JOIN #a")
	fc.send(":s 353 me = #a :me bob carl")
	fc.send(":s 366 me #a :End of NAMES")
	if line := fc.lineWithin(t, "WHO", 5*time.Second); line != "WHO #a" {
		t.Fatalf("sent %q, want WHO #a", line)
	}
	// a later NAMES (the user's /names): no second WHO; then a channel of
	// 501: none either, so the next WHO-ish line never comes
	fc.send(":s 353 me = #a :me bob carl")
	fc.send(":s 366 me #a :End of NAMES")
	fc.send(":me!u@h JOIN #big")
	names := make([]string, 0, 501)
	for i := 0; i < 501; i++ {
		names = append(names, fmt.Sprintf("n%03d", i))
	}
	for i := 0; i < len(names); i += 50 {
		end := min(i+50, len(names))
		fc.sendf(":s 353 me = #big :%s", strings.Join(names[i:end], " "))
	}
	fc.send(":s 366 me #big :End of NAMES")
	if line := fc.lineWithin(t, "WHO", 2500*time.Millisecond); line != "" {
		t.Fatalf("sent %q", line)
	}
}

// lineWithin returns the first line the client sends starting with prefix
// within d, "" for none.
func (fc *fakeConn) lineWithin(t *testing.T, prefix string, d time.Duration) string {
	t.Helper()
	fc.SetReadDeadline(time.Now().Add(d))
	defer fc.SetReadDeadline(time.Time{})
	for {
		line, err := fc.readLine()
		if err != nil {
			return ""
		}
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
}

// published is the Away field a handled line's changes carry, and whether
// there was one.
func publishedAway(changes []*IRCConfigChange) (any, bool) {
	for _, ch := range changes {
		if v, ok := ch.Config["Away"]; ok {
			return v, true
		}
	}
	return nil, false
}

// An AWAY sent through liercd (RecordAway) is saved only once the server
// confirms it: its message on 306 (published with it), cleared on 305. A
// refused one (no 306) saves nothing; a 306 with nothing pending (liercd
// restoring the saved one) keeps it.
func TestAwaySavedOnConfirmation(t *testing.T) {
	c := configClient()
	c.RecordAway("PRIVMSG #a :hi")
	if got, ok := publishedAway(handle(t, c, ":s 306 me :You have been marked as being away")); ok || c.Config.Away != "" {
		t.Fatalf("306 after a PRIVMSG: Away %q, published %v", c.Config.Away, got)
	}

	c.RecordAway("AWAY :out for lunch")
	if c.Config.Away != "" {
		t.Fatalf("saved before the server confirmed: %q", c.Config.Away)
	}
	if got, _ := publishedAway(handle(t, c, ":s 306 me :You have been marked as being away")); got != "out for lunch" || c.Config.Away != "out for lunch" {
		t.Fatalf("after 306: Away %q, published %v", c.Config.Away, got)
	}
	// liercd's own restore after a reconnect: nothing pending, kept
	if got, ok := publishedAway(handle(t, c, ":s 306 me :You have been marked as being away")); ok || c.Config.Away != "out for lunch" {
		t.Fatalf("restore: Away %q, published %v", c.Config.Away, got)
	}
	// a refused change (no 306): the saved one stays
	c.RecordAway("AWAY :something else")
	handle(t, c, ":s 263 me AWAY :Please wait a while and try again.")
	if c.Config.Away != "out for lunch" {
		t.Fatalf("refused: Away %q", c.Config.Away)
	}
	// any message is saved (whose it is, is for the sender to tell)
	c.RecordAway("AWAY :Away (idle)")
	handle(t, c, ":s 306 me :You have been marked as being away")
	if c.Config.Away != "Away (idle)" {
		t.Fatalf("Away %q", c.Config.Away)
	}
	// back: cleared, published as ""
	for _, back := range []string{"AWAY", "AWAY :"} {
		c.Config.Away = "x"
		c.RecordAway(back)
		if got, ok := publishedAway(handle(t, c, ":s 305 me :You are no longer marked as being away")); !ok || got != "" || c.Config.Away != "" {
			t.Errorf("%q: Away %q, published %v", back, c.Config.Away, got)
		}
	}
}

// A saved manual away is set again after registering; none, no AWAY.
func TestAwayRestoredOnConnect(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	cfg := srv.config("me", "#a")
	cfg.Away = "brb"
	newTestClient(t, d, cfg)
	fc := srv.accept(t)
	fc.register(t, "me")
	if line := fc.lineWithin(t, "AWAY", 5*time.Second); line != "AWAY :brb" {
		t.Fatalf("sent %q, want AWAY :brb", line)
	}

	srv2 := newFakeServer(t)
	newTestClient(t, drain(t), srv2.config("me", "#a"))
	fc2 := srv2.accept(t)
	fc2.register(t, "me")
	fc2.expect(t, "JOIN #a")
	if line := fc2.lineWithin(t, "AWAY", 2500*time.Millisecond); line != "" {
		t.Fatalf("sent %q", line)
	}
}

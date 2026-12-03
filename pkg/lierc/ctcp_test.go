package lierc

import (
	"testing"
	"time"
)

// registeredClient starts a client on a fake server and registers it as
// "me", with no channels to join.
func registeredClient(t *testing.T) *fakeConn {
	t.Helper()
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	return fc
}

// expectNotice fails unless the next NOTICE we send is want.
func (fc *fakeConn) expectNotice(t *testing.T, want string) {
	t.Helper()
	if got := fc.expect(t, "NOTICE "); got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

// A CTCP VERSION, to us or to a channel, is answered to its sender.
func TestCTCPVersionAnswered(t *testing.T) {
	fc := registeredClient(t)

	fc.send(":bob!u@h PRIVMSG me :\x01VERSION\x01")
	fc.expectNotice(t, "NOTICE bob :\x01VERSION relaychat\x01")

	fc.send(":carol!u@h PRIVMSG #a :\x01VERSION\x01")
	fc.expectNotice(t, "NOTICE carol :\x01VERSION relaychat\x01")
}

// Other CTCPs, our own echoed request and one with no sender get no
// answer.
func TestCTCPVersionIgnored(t *testing.T) {
	fc := registeredClient(t)

	fc.send(":bob!u@h PRIVMSG me :\x01ACTION waves\x01")
	fc.send(":bob!u@h PRIVMSG me :\x01VERSIONS\x01")
	fc.send(":bob!u@h PRIVMSG me :VERSION")
	fc.send(":me!u@h PRIVMSG bob :\x01VERSION\x01")
	fc.send(":s PRIVMSG me :\x01VERSION\x01")
	// answered, so it's the first NOTICE only if the others weren't
	fc.send(":dave!u@h PRIVMSG me :\x01VERSION\x01")
	fc.expectNotice(t, "NOTICE dave :\x01VERSION relaychat\x01")
}

// A flood of requests gets a few answers, not one each: they share the
// send queue with the user's own lines.
func TestCTCPVersionFloodLimited(t *testing.T) {
	fc := registeredClient(t)

	for range 10 {
		fc.send(":bob!u@h PRIVMSG me :\x01VERSION\x01")
	}
	for range ctcpBurst {
		fc.expectNotice(t, "NOTICE bob :\x01VERSION relaychat\x01")
	}
	fc.expectNo(t, "NOTICE ", 1500*time.Millisecond)
}

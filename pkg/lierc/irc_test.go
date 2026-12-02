package lierc

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lierc/lierc/pkg/ircwire"
)

func TestBackoff(t *testing.T) {
	old := retryUnit
	retryUnit = 15 * time.Second
	t.Cleanup(func() { retryUnit = old })
	for retries, want := range map[int]time.Duration{
		1: 15 * time.Second, 2: 30 * time.Second, 20: 300 * time.Second, 25: 300 * time.Second,
	} {
		if got := backoff(retries); got != want {
			t.Errorf("backoff(%d) = %s, want %s", retries, got, want)
		}
	}
}

func registered(c *IRCClient) bool {
	c.RLock()
	defer c.RUnlock()
	return c.Registered
}

func waitRegistered(t *testing.T, c *IRCClient) {
	t.Helper()
	eventually(t, "registration", func() bool { return registered(c) })
}

// disconnected matches a status for a lost connection: not connected, with
// an error, and not one of the messages liercd itself sets.
func disconnected(s *IRCClientStatus) bool {
	return !s.Connected && s.Message != "" && s.Message != "Connecting" &&
		s.Message != "Closing connection" && !strings.HasPrefix(s.Message, "Reconnecting in")
}

// expectNoLine fails if exactly line arrives within d.
func (fc *fakeConn) expectNoLine(t *testing.T, want string, d time.Duration) {
	t.Helper()
	fc.SetReadDeadline(time.Now().Add(d))
	defer fc.SetReadDeadline(time.Time{})
	for {
		line, err := fc.readLine()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return
			}
			t.Fatal(err)
		}
		if line == want {
			t.Fatalf("unexpected %q", line)
		}
	}
}

// requestNick asks for nick the way the command API does.
func requestNick(t *testing.T, c *IRCClient, nick string) {
	t.Helper()
	c.RequestNick(nick)
	if !c.Send("NICK " + nick) {
		t.Fatalf("NICK %s not queued", nick)
	}
}

// expectNo fails if a line starting with prefix arrives within d.
func (fc *fakeConn) expectNo(t *testing.T, prefix string, d time.Duration) {
	t.Helper()
	fc.SetReadDeadline(time.Now().Add(d))
	defer fc.SetReadDeadline(time.Time{})
	for {
		line, err := fc.readLine()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return
			}
			t.Fatal(err)
		}
		if strings.HasPrefix(line, prefix) {
			t.Fatalf("unexpected %q", line)
		}
	}
}

func TestRegisterAndJoin(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me", "#a", "#b key"))

	fc := srv.accept(t)
	fc.expect(t, "CAP LS")
	fc.send(":s CAP * LS :account-tag echo-message message-tags")
	fc.expect(t, "CAP REQ account-tag")
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * ACK :account-tag")
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.send(":s 001 me :Welcome")
	fc.send(":s 005 me PREFIX=(qov)~@+ NETWORK=Test :are supported")
	// joins wait for the end of registration, when PREFIX is known
	fc.expectNo(t, "JOIN", 100*time.Millisecond)
	fc.send(":s 376 me :End of MOTD")
	fc.expect(t, "JOIN #a")
	fc.expect(t, "JOIN #b key")

	d.nextMessage(t, "Connected")
	if got := d.messages()[:2]; !reflect.DeepEqual(got, []string{"Connecting", "Connected"}) {
		t.Errorf("statuses %q", got)
	}

	fc.send(":me!u@h JOIN #a")
	fc.send(":s 353 me = #a :~alice @bob carol")
	fc.send(":s 366 me #a :End of NAMES")

	var data *IRCClientData
	eventually(t, "#a's nicks", func() bool {
		c.RLock()
		defer c.RUnlock()
		data = c.ClientData()
		for _, ch := range data.Channels {
			if ch.Name == "#a" && len(ch.Nicks) == 4 {
				return true
			}
		}
		return false
	})
	nicks := data.Channels[0].Nicks
	sort.Strings(nicks)
	// our own JOIN gave our user@host
	if want := []string{"@bob", "carol", "me!u@h", "~alice"}; !reflect.DeepEqual(nicks, want) {
		t.Errorf("#a nicks %q, want %q", nicks, want)
	}
	found := false
	for _, tok := range data.Isupport {
		found = found || tok == "PREFIX=(qov)~@+"
	}
	if !found {
		t.Errorf("Isupport %q lacks PREFIX", data.Isupport)
	}
	caps := append([]string{}, data.CapsAcked...)
	sort.Strings(caps)
	if want := []string{"account-tag", "echo-message", "message-tags"}; !reflect.DeepEqual(caps, want) {
		t.Errorf("CapsAcked %q, want %q", caps, want)
	}
	if !c.CapEnabled("echo-message") || c.CapEnabled("sasl") {
		t.Errorf("CapEnabled: echo-message %v, sasl %v", c.CapEnabled("echo-message"), c.CapEnabled("sasl"))
	}
	if data.Nick != "me" || !data.Registered {
		t.Errorf("Nick %q Registered %v", data.Nick, data.Registered)
	}
}

// saslStart answers CAP with sasl, ACKs the REQs, reads AUTHENTICATE PLAIN,
// asks for the payload and checks it.
func saslStart(t *testing.T, fc *fakeConn) {
	t.Helper()
	fc.expect(t, "CAP LS")
	fc.send(":s CAP * LS :echo-message message-tags sasl")
	for {
		line := fc.expect(t, "")
		if caps, ok := strings.CutPrefix(line, "CAP REQ "); ok {
			fc.sendf(":s CAP * ACK :%s", strings.TrimPrefix(caps, ":"))
		}
		if line == "AUTHENTICATE PLAIN" {
			break
		}
	}
	fc.send("AUTHENTICATE +")
	payload := strings.TrimPrefix(fc.expect(t, "AUTHENTICATE "), "AUTHENTICATE ")
	got, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "user\x00user\x00pass" {
		t.Fatalf("SASL payload %q", got)
	}
}

func TestSASL(t *testing.T) {
	config := func(srv *fakeServer) *IRCConfig {
		cfg := srv.config("user")
		cfg.Pass, cfg.SASL = "pass", true
		return cfg
	}

	t.Run("success", func(t *testing.T) {
		fastRetries(t)
		srv := newFakeServer(t)
		d := drain(t)
		c := newTestClient(t, d, config(srv))
		fc := srv.accept(t)
		saslStart(t, fc)
		fc.send(":s 903 user :SASL authentication successful")
		fc.expect(t, "CAP END")
		fc.welcome("user")
		waitRegistered(t, c)
	})

	t.Run("failure", func(t *testing.T) {
		fastRetries(t)
		srv := newFakeServer(t)
		d := drain(t)
		newTestClient(t, d, config(srv))
		fc := srv.accept(t)
		saslStart(t, fc)
		fc.send(":s 904 user :SASL authentication failed")
		d.nextMessage(t, "Connected")
		d.next(t, "disconnected", disconnected)
		d.nextMessage(t, "Reconnecting in 20ms")
	})
}

// A 432 for the configured nick during registration ends the attempt at
// once, says why, and doesn't reconnect: the same nick can't work.
func TestErroneousNickStops(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("bad.nick"))
	fc := srv.accept(t)
	fc.expect(t, "NICK bad.nick")
	fc.send(":s 432 * bad.nick :Erroneous Nickname")

	want := `Nickname "bad.nick" isn't allowed by the server: Erroneous Nickname`
	d.nextMessage(t, want)
	// retries are 20ms apart, so a reconnect would be well inside this
	srv.noAccept(t, 300*time.Millisecond)
	for _, m := range d.messages() {
		if strings.HasPrefix(m, "Reconnecting in") {
			t.Errorf("statuses %q include a reconnect", d.messages())
		}
	}
	c.RLock()
	status := c.Status()
	c.RUnlock()
	if status.Connected || status.Message != want {
		t.Errorf("status %+v", status)
	}
}

// A 432 for one of our fallbacks (most likely too long) shortens what it
// was built on instead of adding more underscores.
func TestErroneousFallbackShortened(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("verylongnick"))
	fc := srv.accept(t)
	fc.expect(t, "NICK verylongnick")
	fc.send(":s 433 * verylongnick :in use")
	fc.expect(t, "NICK verylongnick_")
	fc.send(":s 432 * verylongnick_ :Erroneous Nickname")
	if got := fc.expect(t, "NICK "); got != "NICK verylongnic_" {
		t.Fatalf("after 432: %q", got)
	}
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.welcome("verylongnic_")
	waitRegistered(t, c)
	if nick := clientNick(c); nick != "verylongnic_" {
		t.Errorf("Nick %q", nick)
	}
}

// When shortening leaves nothing to try, the connection stops as for a
// refused configured nick.
func TestNoNickLeftStops(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("ab"))
	fc := srv.accept(t)
	fc.expect(t, "NICK ab")
	fc.send(":s 433 * ab :in use")
	fc.expect(t, "NICK ab_")
	fc.send(":s 432 * ab_ :Erroneous Nickname")
	fc.expect(t, "NICK a_")
	fc.send(":s 432 * a_ :Erroneous Nickname")

	d.nextMessage(t, "Couldn't find a nickname the server allows: Erroneous Nickname")
	srv.noAccept(t, 300*time.Millisecond)
}

// A nick in use during registration gets "_" appended, again for each
// refusal (our handler, not irc-go's nick_0, nick_1).
func TestNickInUseAtRegistration(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.expect(t, "NICK me")
	fc.send(":s 433 * me :in use")
	if got := fc.expect(t, "NICK "); got != "NICK me_" {
		t.Fatalf("after 433: %q", got)
	}
	fc.send(":s 437 * me_ :temporarily unavailable")
	if got := fc.expect(t, "NICK "); got != "NICK me__" {
		t.Fatalf("after 437: %q", got)
	}
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.welcome("me__")
	waitRegistered(t, c)
	if nick := clientNick(c); nick != "me__" {
		t.Errorf("Nick %q", nick)
	}
}

// A server that cuts a NICK to its nick length refuses the cut nick: the
// last character before the "_"s becomes one, keeping the length,
// instead of appending "_" again (which the server would cut back off).
func TestNickCutAtRegistration(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("ninechars"))
	fc := srv.accept(t)
	fc.expect(t, "NICK ninechars")
	fc.send(":s 433 * ninechars :in use")
	fc.expect(t, "NICK ninechars_")
	// the server cut ninechars_ to nine characters
	fc.send(":s 433 * ninechars :in use")
	if got := fc.expect(t, "NICK "); got != "NICK ninechar_" {
		t.Fatalf("after a cut nick: %q", got)
	}
	// not cut: appended as usual, then cut again
	fc.send(":s 433 * ninechar_ :in use")
	fc.expect(t, "NICK ninechar__")
	fc.send(":s 433 * ninechar_ :in use")
	if got := fc.expect(t, "NICK "); got != "NICK ninecha__" {
		t.Fatalf("after a second cut: %q", got)
	}
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.welcome("ninecha__")
	waitRegistered(t, c)
}

// A refusal that doesn't name the nick ("433 * :reason") is for the one
// sent last; its reason isn't taken for a nick.
func TestShortNickRefusal(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.expect(t, "NICK me")
	fc.send(":s 433 * :Nickname is already in use")
	if got := fc.expect(t, "NICK "); got != "NICK me_" {
		t.Fatalf("after a short 433: %q", got)
	}
	fc.send(":s 433 me_ :Nickname is already in use")
	if got := fc.expect(t, "NICK "); got != "NICK me__" {
		t.Fatalf("after a second: %q", got)
	}
}

// After maxNickTries refusals the attempt is given up with a status
// saying why, and liercd reconnects later (unlike a refused configured
// nick, which stops it).
func TestNickTriesCapped(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	nick := "me"
	fc.expect(t, "NICK "+nick)
	for i := 0; i < maxNickTries; i++ {
		fc.send(":s 433 * " + nick + " :in use")
		nick += "_"
		if got := fc.expect(t, "NICK "); got != "NICK "+nick {
			t.Fatalf("try %d: %q", i+1, got)
		}
	}
	fc.send(":s 433 * " + nick + " :in use")
	d.nextMessage(t, "Couldn't find a free nickname: in use")
	d.nextMessage(t, "Reconnecting in 20ms")
	fc = srv.accept(t)
	// a new attempt starts again from the configured nick
	fc.expect(t, "NICK me")
}

func TestDisconnectReconnects(t *testing.T) {
	fastRetries(t)
	// every registered connection counts as having lasted
	old := stableAfter
	stableAfter = 0
	t.Cleanup(func() { stableAfter = old })
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))

	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	fc.close()
	d.next(t, "disconnected", disconnected)
	d.nextMessage(t, "Reconnecting in 20ms")

	fc = srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	// a registered connection that lasted resets the retries, so this is
	// the first retry again
	fc.close()
	d.next(t, "disconnected", disconnected)
	d.nextMessage(t, "Reconnecting in 20ms")

	// without registering, the retries grow
	fc = srv.accept(t)
	fc.expect(t, "NICK")
	fc.close()
	d.nextMessage(t, "Reconnecting in 40ms")
	srv.accept(t)
}

func TestDropDuringRegistrationReconnects(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.expect(t, "NICK")
	fc.close()
	d.nextMessage(t, "Reconnecting in 20ms")
	srv.accept(t)
}

// Destroy while waiting to reconnect returns at once, and the reconnect
// never happens: the wait is short, so a reconnect Destroy failed to
// cancel would arrive well inside noAccept's window.
func TestDestroyWhileSleeping(t *testing.T) {
	fastRetries(t)
	retryUnit = 200 * time.Millisecond
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	fc.close()
	d.nextMessage(t, "Reconnecting in 200ms")

	start := time.Now()
	c.Destroy()
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("Destroy took %s", elapsed)
	}
	srv.noAccept(t, 3*retryUnit)
}

func TestDestroyDuringRegistration(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	srv.accept(t)
	d.nextMessage(t, "Connected")

	start := time.Now()
	c.Destroy()
	if elapsed := time.Since(start); elapsed > destroyTimeout+time.Second {
		t.Errorf("Destroy took %s", elapsed)
	}
	// retries are 20ms apart, so a reconnect would be well inside this
	srv.noAccept(t, 200*time.Millisecond)
}

// A Destroy that starts while a connection is publishing "Connected"
// publishes "Closing connection" after it, not before. The hook runs
// Destroy at the moment the old code was exposed: after onConnected had
// decided to publish, before it did.
func TestDestroyOrderedAfterConnected(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	client := make(chan *IRCClient, 1)
	var once sync.Once
	destroyed := make(chan struct{})
	testHookConnected = func() {
		once.Do(func() {
			c := <-client
			go func() {
				c.Destroy()
				close(destroyed)
			}()
			// let Destroy run as far as it can before we publish
			time.Sleep(100 * time.Millisecond)
		})
	}
	t.Cleanup(func() { testHookConnected = nil })
	// the client connects in the background, so the hook can't run
	// before the client is handed over
	client <- newTestClient(t, d, srv.config("me"))
	srv.accept(t)
	select {
	case <-destroyed:
	case <-time.After(5 * time.Second):
		t.Fatal("Destroy didn't return")
	}

	msgs := d.messages()
	connected, closing := -1, -1
	for i, m := range msgs {
		if m == "Connected" && connected < 0 {
			connected = i
		}
		if m == "Closing connection" && closing < 0 {
			closing = i
		}
	}
	if connected < 0 || closing < 0 || closing < connected {
		t.Errorf("statuses %q: want Connected before Closing connection", msgs)
	}
}

// Destroy during a dial that hasn't finished (here a TLS handshake the
// server never answers) cancels it and returns at once, without
// "Connected" and without reconnecting.
func TestDestroyDuringDial(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	config := srv.config("me")
	config.Ssl = true
	c := newTestClient(t, d, config)
	srv.accept(t)
	// the handshake is now waiting on a server that won't answer
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	c.Destroy()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Destroy took %s", elapsed)
	}
	for _, m := range d.messages() {
		if m == "Connected" {
			t.Errorf("statuses %q include Connected", d.messages())
		}
	}
	srv.noAccept(t, 200*time.Millisecond)
}

func TestClientDataConcurrent(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.send(":me!u@h JOIN #a")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			c.RLock()
			json.Marshal(c.ClientData())
			c.RUnlock()
		}
	}()

	for i := 0; i < 100; i++ {
		fc.sendf(":n%d!u@h JOIN #a", i)
		fc.sendf(":n%d!u@h PART #a", i)
	}
	fc.send(":s PRIVMSG me :done")
	eventually(t, "the last line", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, e := range d.events {
			if e.Message.Command == "PRIVMSG" {
				return true
			}
		}
		return false
	})
	close(stop)
	wg.Wait()
}

// Handlers run as irc-go callbacks: a QUIT from the server updates the
// channels and is published to Message once, with the channels it left:
// not again plainly, as other lines are, which the logger would skip.
func TestQuitThroughCallbacks(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me", "#a"))
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.expect(t, "JOIN #a")
	fc.send(":me!u@h JOIN #a")
	fc.send(":s 353 me = #a :me bob carol")
	fc.send(":s 366 me #a :End of NAMES")
	fc.send(":carol!c@x NICK carl")
	line := "@time=2026-11-03T00:00:00.000Z :bob!b@x QUIT :gone"
	fc.send(line)

	var multi *ircwire.IRCClientMessage
	eventually(t, "QUIT with channels on Message", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, m := range d.events {
			if m.Message.Command == "QUIT" && m.Channels != nil {
				multi = m
				return true
			}
		}
		return false
	})
	if multi.Id != "c1" || !reflect.DeepEqual(multi.Channels, []string{"#a"}) || multi.Message.Prefix.Name != "bob" {
		t.Errorf("multi %+v, message %+v", multi, multi.Message)
	}
	if multi.Message.Tags["time"] != "2026-11-03T00:00:00.000Z" {
		t.Errorf("multi tags %v", multi.Message.Tags)
	}
	// a line after it, so the QUIT's plain copy, if any, is in
	fc.send(":bob2!b@x PRIVMSG #a :after")
	d.waitEvent(t, "PRIVMSG")
	d.mu.Lock()
	count := map[string]int{}
	for _, m := range d.events {
		count[m.Message.Command]++
		if (m.Message.Command == "QUIT" || m.Message.Command == "NICK") && m.Channels == nil {
			t.Errorf("%s published without its channels", m.Message.Command)
		}
	}
	d.mu.Unlock()
	if count["QUIT"] != 1 || count["NICK"] != 1 {
		t.Errorf("QUIT published %d times, NICK %d, want once each", count["QUIT"], count["NICK"])
	}
	c.RLock()
	_, inChannel := c.Channels["#a"].Nicks["bob"]
	c.RUnlock()
	if inChannel {
		t.Error("bob still in #a")
	}
}

// Our JOIN, PART and a KICK of us, arriving through irc-go's callbacks,
// publish the whole new channel list as the Config of that line; joining a
// channel already in the config changes nothing.
func TestChannelChangesPublished(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me", "#a"))
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.expect(t, "JOIN #a")
	fc.send(":me!u@h JOIN #a")
	fc.send(":me!u@h JOIN #b")
	fc.send(":me!u@h PART #a :bye")
	fc.send(":op!o@h KICK #b me :out")

	want := []string{
		`JOIN {"Channels":["#a","#b"]}`,
		`PART {"Channels":["#b"]}`,
		`KICK {"Channels":[]}`,
	}
	eventually(t, "3 config changes", func() bool { return len(d.changedLines()) >= len(want) })
	changes := d.changedLines()
	if len(changes) != len(want) {
		t.Fatalf("%d config changes, want %d", len(changes), len(want))
	}
	for i, line := range changes {
		b, _ := json.Marshal(line.Config)
		if got := line.Message.Command + " " + string(b); got != want[i] || line.Id != "c1" {
			t.Errorf("change %d: %s on %s, want %s", i, got, line.Id, want[i])
		}
	}
	c.RLock()
	n := len(c.Channels)
	c.RUnlock()
	if n != 0 {
		t.Errorf("%d channels left", n)
	}
}

func TestPortMap(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	user, local, remote, remoteIP, ok := c.PortMap()
	if !ok {
		t.Fatal("not connected")
	}
	// the configured username
	if user != "me" {
		t.Errorf("user %q, want me", user)
	}
	if want := strconv.Itoa(fc.RemoteAddr().(*net.TCPAddr).Port); local != want {
		t.Errorf("local port %s, want %s", local, want)
	}
	if want := strconv.Itoa(srv.port); remote != want {
		t.Errorf("remote port %s, want %s", remote, want)
	}
	if remoteIP != "127.0.0.1" {
		t.Errorf("remote ip %q, want 127.0.0.1", remoteIP)
	}
}

// An IRC server asks for ident as soon as it accepts the TCP connection,
// while the TLS handshake is still going on (Libera does). The connection
// is in the portmap from the TCP connect, not just once TLS is up, and
// leaves it when the handshake fails.
func TestPortMapDuringTLSHandshake(t *testing.T) {
	fastRetries(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// the dial guard lets the default network through (as newFakeServer)
	t.Setenv("DEFAULT_NETWORK_HOST", "127.0.0.1")
	t.Setenv("DEFAULT_NETWORK_PORT", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- conn // never answers the ClientHello
		}
	}()
	d := drain(t)
	c := newTestClient(t, d, &IRCConfig{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Ssl: true, Nick: "me", User: "me"})

	var server net.Conn
	select {
	case server = <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("no connection")
	}
	var local string
	var ok bool
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, local, _, _, ok = c.PortMap(); ok {
			break
		}
	}
	if !ok {
		t.Fatal("not in the portmap while the TLS handshake is under way")
	}
	if want := strconv.Itoa(server.RemoteAddr().(*net.TCPAddr).Port); local != want {
		t.Errorf("local port %s, want %s", local, want)
	}

	// the handshake fails: the attempt's socket leaves the portmap
	server.Close()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, l, _, _, ok := c.PortMap(); !ok || l != local {
			return
		}
	}
	t.Error("still in the portmap after the handshake failed")
}

// fastKeepAlive makes irc-go PING (and try to regain its preferred nick)
// every 200ms for the test's duration. irc-go needs KeepAlive ≥ Timeout,
// and an unanswered PING is fatal at the next Timeout tick, which the fake
// server's readLine answers.
func fastKeepAlive(t *testing.T) {
	oldTimeout, oldKeepAlive := ircTimeout, ircKeepAlive
	ircTimeout = 100 * time.Millisecond
	ircKeepAlive = 200 * time.Millisecond
	t.Cleanup(func() { ircTimeout, ircKeepAlive = oldTimeout, oldKeepAlive })
}

// changedLines is the lines published so far that carry a config change.
func (d *drained) changedLines() []*ircwire.IRCClientMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	var lines []*ircwire.IRCClientMessage
	for _, e := range d.events {
		if e.Config != nil {
			lines = append(lines, e)
		}
	}
	return lines
}

// changed is the config changes published so far, each as its connection
// and fields.
func (d *drained) changed() []*IRCConfigChange {
	var changes []*IRCConfigChange
	for _, e := range d.changedLines() {
		changes = append(changes, &IRCConfigChange{Id: e.Id, Config: e.Config})
	}
	return changes
}

// registerFallback registers as me_, the server refusing "me" with 433.
func registerFallback(t *testing.T, fc *fakeConn) {
	t.Helper()
	fc.expect(t, "NICK me")
	fc.send(":s 433 * me :in use")
	if got := fc.expect(t, "NICK "); got != "NICK me_" {
		t.Fatalf("after 433: %q", got)
	}
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.welcome("me_")
}

func clientNick(c *IRCClient) string {
	c.RLock()
	defer c.RUnlock()
	return c.ClientData().Nick
}

func TestRequestedNickNotReverted(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	requestNick(t, c, "new")
	if got := fc.expect(t, "NICK "); got != "NICK new" {
		t.Fatalf("sent %q", got)
	}
	fc.send(":me!u@h NICK new")
	fc.expectNo(t, "NICK me", 600*time.Millisecond)

	// the change rides on the NICK itself, published with its channels
	changes := d.changedLines()
	if len(changes) != 1 {
		t.Fatalf("%d lines with config changes, want 1", len(changes))
	}
	b, _ := json.Marshal(changes[0].Config)
	if got := changes[0].Message.Command + " " + string(b); got != `NICK {"Nick":"new"}` || changes[0].Channels == nil {
		t.Errorf("published %s (channels %v), want NICK {\"Nick\":\"new\"} with its channels", got, changes[0].Channels)
	}
}

// A refused request just ends: nothing is restored or retried.
func TestRefusedNickNotRetried(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	requestNick(t, c, "taken")
	if got := fc.expect(t, "NICK "); got != "NICK taken" {
		t.Fatalf("sent %q", got)
	}
	fc.send(":s 433 me taken :in use")
	fc.expectNo(t, "NICK", 600*time.Millisecond)

	if got := changed(t, d.changed()); got != "" {
		t.Errorf("published %s", got)
	}
	c.RLock()
	requested := c.requestedNick
	c.RUnlock()
	if requested != "" {
		t.Errorf("requestedNick %q", requested)
	}
}

// A 435 (banned in a channel) or 438 (too fast) refusing the requested
// nick ends the request like a 433, so a later rename to that nick (by
// services, say) isn't saved as though it were asked for.
func TestNickChangeRefusalsEndRequest(t *testing.T) {
	for _, refusal := range []string{
		":s 435 me taken #chan :Cannot change nickname while banned on channel",
		":s 438 me taken :Nick change too fast. Please wait 20 seconds.",
	} {
		t.Run(refusal[3:6], func(t *testing.T) {
			fastRetries(t)
			srv := newFakeServer(t)
			d := drain(t)
			c := newTestClient(t, d, srv.config("me"))
			fc := srv.accept(t)
			fc.register(t, "me")
			waitRegistered(t, c)

			requestNick(t, c, "taken")
			fc.expect(t, "NICK taken")
			fc.send(refusal)
			fc.send(":me!u@h NICK taken")
			eventually(t, "rename handled", func() bool { return c.CurrentNick() == "taken" })
			c.RLock()
			requested := c.requestedNick
			c.RUnlock()
			if requested != "" {
				t.Errorf("requestedNick %q", requested)
			}
			if got := changed(t, d.changed()); got != "" {
				t.Errorf("published %s", got)
			}
		})
	}
}

// Two quick requests: the server confirming the first after the second
// was sent mustn't send us back to the first. Nothing at all is sent in
// reply to a confirmation (irc-go has KeepNick), and keepalives don't
// ask for either nick.
func TestLateConfirmationKeepsLatestRequest(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	requestNick(t, c, "a")
	fc.expect(t, "NICK a")
	requestNick(t, c, "b")
	fc.expect(t, "NICK b")
	fc.send(":me!u@h NICK a")
	fc.expectNo(t, "NICK", 600*time.Millisecond)
	fc.send(":a!u@h NICK b")
	fc.expectNo(t, "NICK", 600*time.Millisecond)

	if got, want := changed(t, d.changed()), `{"Id":"c1","Config":{"Nick":"b"}}`; got != want {
		t.Errorf("published %s, want %s", got, want)
	}
	if nick := clientNick(c); nick != "b" {
		t.Errorf("Nick %q", nick)
	}
}

func TestServerRenameNotFought(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	fc.send(":me!u@h NICK Guest1")
	fc.expectNo(t, "NICK me", 600*time.Millisecond)

	if got := changed(t, d.changed()); got != "" {
		t.Errorf("published %s", got)
	}
	if nick := clientNick(c); nick != "Guest1" {
		t.Errorf("Nick %q", nick)
	}
}

// A refused request after a services rename goes back to the rename, not
// the configured nick.
func TestRefusedNickAfterRenameNotFought(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	fc.send(":me!u@h NICK Guest1")
	eventually(t, "the rename", func() bool { return clientNick(c) == "Guest1" })
	requestNick(t, c, "x")
	if got := fc.expect(t, "NICK x"); got != "NICK x" {
		t.Fatalf("sent %q", got)
	}
	fc.send(":s 433 Guest1 x :in use")
	fc.expectNo(t, "NICK me", 600*time.Millisecond)

	if nick := clientNick(c); nick != "Guest1" {
		t.Errorf("Nick %q", nick)
	}
}

// After registering under a fallback, liercd keeps it: irc-go doesn't ask
// for the configured nick on its keepalive ticks.
func TestNoRegainAfterFallback(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	registerFallback(t, fc)
	waitRegistered(t, c)

	// about 3 keepalive ticks
	fc.expectNoLine(t, "NICK me", 600*time.Millisecond)
	if nick := clientNick(c); nick != "me_" {
		t.Errorf("Nick %q", nick)
	}
	if got := changed(t, d.changed()); got != "" {
		t.Errorf("published %s", got)
	}
}

// A request the server confirms in different case is saved as the server
// spells it, and irc-go doesn't then change it back to the request's case.
func TestRequestedNickCaseKept(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	requestNick(t, c, "Mixed")
	fc.expect(t, "NICK Mixed")
	fc.send(":me!u@h NICK mixed")
	eventually(t, "nick saved", func() bool { return len(d.changed()) > 0 })
	if got, want := changed(t, d.changed()), `{"Id":"c1","Config":{"Nick":"mixed"}}`; got != want {
		t.Errorf("published %s, want %s", got, want)
	}
	fc.expectNoLine(t, "NICK Mixed", 600*time.Millisecond)
}

// A nick request while disconnected is recorded but its NICK isn't
// queued, and neither blocks.
func TestRequestNickWhileDisconnected(t *testing.T) {
	fastRetries(t)
	retryUnit = time.Hour
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	fc.close()
	d.nextMessage(t, "Reconnecting in 1h0m0s")

	done := make(chan bool)
	go func() {
		c.RequestNick("new")
		done <- c.Send("NICK new")
	}()
	select {
	case queued := <-done:
		if queued {
			t.Error("NICK queued while disconnected")
		}
	case <-time.After(time.Second):
		t.Fatal("RequestNick or Send blocked")
	}
}

// Each connection starts with the configured nick, not the last one's.
func TestNickResetOnReconnect(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	registerFallback(t, fc)
	waitRegistered(t, c)
	if nick := clientNick(c); nick != "me_" {
		t.Fatalf("Nick %q", nick)
	}

	fc.close()
	d.nextMessage(t, "Reconnecting in 20ms")
	fc = srv.accept(t)
	fc.expect(t, "NICK me")
	if nick := clientNick(c); nick != "me" {
		t.Errorf("before 001: Nick %q, want me", nick)
	}
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.welcome("me")
	waitRegistered(t, c)
}

// The acked caps are read from irc-go only once Connect has returned, and
// are unknown again once the connection ends; a message sent while
// disconnected isn't queued, so it isn't echoed either way.
func TestAckedCapsWhileRegistered(t *testing.T) {
	fastRetries(t)
	retryUnit = time.Hour
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.expect(t, "CAP LS")
	fc.send(":s CAP * LS :echo-message message-tags")
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.send(":s 001 me :Welcome")
	d.waitEvent(t, "001")
	// irc-go's acked caps are only read once Connect has returned, at the
	// end of MOTD, so on a first connection they're unknown until then
	if c.CapEnabled("echo-message") {
		t.Error("echo-message read before Connect returned")
	}
	fc.send(":s 376 me :End of MOTD")
	waitRegistered(t, c)
	if !c.CapEnabled("echo-message") {
		t.Error("echo-message unknown when registered")
	}

	fc.close()
	d.nextMessage(t, "Reconnecting in 1h0m0s")
	if c.CapEnabled("echo-message") {
		t.Error("echo-message still known while disconnected")
	}
	if c.Send("PRIVMSG #a :hi") {
		t.Error("Send while disconnected was queued")
	}
}

// A server that welcomes us in the same write as its CAP ACK, before our
// CAP END, makes irc-go write its acked caps while we handle 001, 005 and
// 376. We must not read them until Connect returns: under -race this test
// fails if we do, and in production concurrent map access kills liercd.
func TestCapsAckedWithEarlyWelcome(t *testing.T) {
	fastRetries(t)
	d := drain(t)
	for i := 0; i < 20; i++ {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			srv := newFakeServer(t)
			c := newTestClient(t, d, srv.config("me"))
			fc := srv.accept(t)
			fc.expect(t, "CAP LS")
			fc.send(":s CAP * LS :echo-message message-tags")
			fc.expect(t, "CAP REQ")
			fc.Write([]byte(":s CAP * ACK :echo-message message-tags\r\n" +
				":s 001 me :Welcome\r\n" +
				":s 005 me PREFIX=(ov)@+ :are supported\r\n" +
				":s 376 me :End of MOTD\r\n"))
			eventually(t, "echo-message acked", func() bool { return c.CapEnabled("echo-message") })
		})
	}
}

// waitEvent waits for a line with command cmd to have been published.
func (d *drained) waitEvent(t *testing.T, cmd string) {
	t.Helper()
	eventually(t, cmd+" published", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, e := range d.events {
			if e.Message.Command == cmd {
				return true
			}
		}
		return false
	})
}

// Setup finishes when irc-go has registered, at the end of MOTD, not at
// 001: only then is the client Registered, its PREFIX read and its
// channels joined, once, however many MOTDs follow.
func TestRegisteredAfterSetup(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me", "#a"))
	fc := srv.accept(t)
	fc.expect(t, "CAP LS")
	fc.send(":s CAP * LS :echo-message message-tags")
	fc.send(":s CAP * ACK :echo-message")
	fc.send(":s CAP * ACK :message-tags")
	fc.send(":s CAP * NAK :account-tag") // not offered
	fc.send(":s CAP * NAK :draft/metadata-2")
	fc.send(":s CAP * NAK :userhost-in-names")
	fc.send(":s CAP * NAK :away-notify")
	fc.expect(t, "CAP END")
	fc.send(":s 001 me :Welcome")
	fc.send(":s 005 me PREFIX=(qov)~@+ :are supported")
	d.waitEvent(t, "005")
	if c.IsRegistered() {
		t.Error("Registered at 001")
	}
	fc.expectNo(t, "JOIN", 100*time.Millisecond)

	fc.send(":s 376 me :End of MOTD")
	fc.expect(t, "JOIN #a")
	waitRegistered(t, c)
	c.RLock()
	prefix := c.prefixes()
	c.RUnlock()
	if want := [][]byte{{'~', 'q'}, {'@', 'o'}, {'+', 'v'}}; !reflect.DeepEqual(prefix, want) {
		t.Errorf("prefix %q, want %q", prefix, want)
	}

	// a later MOTD doesn't join again
	fc.send(":s 422 me :No MOTD")
	fc.expectNo(t, "JOIN", 200*time.Millisecond)
}

// Only a nick change we asked for is saved: not a different nick than the
// one requested, nor someone else taking the requested nick; the match is
// case-insensitive.
func TestNickChangeOnlySavesRequested(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	requestNick(t, c, "wanted")
	fc.expect(t, "NICK wanted")
	fc.send(":me!u@h NICK other")
	eventually(t, "nick other", func() bool { return c.CurrentNick() == "other" })

	requestNick(t, c, "Mixed")
	fc.expect(t, "NICK Mixed")
	fc.send(":other!u@h NICK mixed")
	eventually(t, "nick saved", func() bool { return len(d.changed()) > 0 })
	if got, want := changed(t, d.changed()), `{"Id":"c1","Config":{"Nick":"mixed"}}`; got != want {
		t.Errorf("published %s, want %s", got, want)
	}

	requestNick(t, c, "bob2")
	fc.expect(t, "NICK bob2")
	fc.send(":bob!u@h NICK bob2")
	fc.send(":s 422 me :No MOTD") // a marker after bob's NICK
	d.waitEvent(t, "422")
	if n := len(d.changed()); n != 1 {
		t.Errorf("%d config changes, want 1", n)
	}
	if nick := c.CurrentNick(); nick != "mixed" {
		t.Errorf("nick %q after someone else's change", nick)
	}
}

// An over-long line drops the connection, and the status says why.
func TestReadQExceeded(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	fc.Write([]byte(":s PRIVMSG me :" + strings.Repeat("x", 9000)))
	s := d.next(t, "disconnected", disconnected)
	if !strings.Contains(s.Message, "readQ") {
		t.Errorf("status %q", s.Message)
	}
}

// A nick request pending when the connection drops doesn't carry over to
// the next one.
func TestNickRequestClearedOnReconnect(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	requestNick(t, c, "taken")
	fc.expect(t, "NICK taken")
	fc.close()
	d.nextMessage(t, "Reconnecting in 20ms")

	fc = srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)
	c.RLock()
	requested := c.requestedNick
	c.RUnlock()
	if requested != "" {
		t.Errorf("requestedNick %q", requested)
	}
}

// A connection the server drops soon after 001 doesn't reset the backoff,
// so a server that kills us on registering isn't retried every
// retryUnit; one that lasted stableAfter does.
func TestBackoffResetOnlyAfterStableConnection(t *testing.T) {
	cycle := func(t *testing.T, srv *fakeServer, d *drained, want string) {
		t.Helper()
		fc := srv.accept(t)
		fc.register(t, "me")
		d.nextMessage(t, "Connected")
		fc.close()
		d.next(t, "disconnected", disconnected)
		d.nextMessage(t, want)
	}

	t.Run("dropped at once", func(t *testing.T) {
		fastRetries(t)
		srv := newFakeServer(t)
		d := drain(t)
		newTestClient(t, d, srv.config("me"))
		cycle(t, srv, d, "Reconnecting in 20ms")
		cycle(t, srv, d, "Reconnecting in 40ms")
		cycle(t, srv, d, "Reconnecting in 60ms")
	})

	t.Run("lasted", func(t *testing.T) {
		fastRetries(t)
		old := stableAfter
		stableAfter = 0
		t.Cleanup(func() { stableAfter = old })
		srv := newFakeServer(t)
		d := drain(t)
		newTestClient(t, d, srv.config("me"))
		cycle(t, srv, d, "Reconnecting in 20ms")
		cycle(t, srv, d, "Reconnecting in 20ms")
	})
}

// A new client doesn't connect until Start, so whoever creates it can
// list it first: liercd adds it to its portmap, and identd's lookup of
// the connection (made as soon as the server accepts it) finds it.
func TestConnectsOnStart(t *testing.T) {
	srv := newFakeServer(t)
	d := drain(t)
	c := NewIRCClient(srv.config("me"), "c1", d)
	t.Cleanup(c.Destroy)
	srv.noAccept(t, 200*time.Millisecond)
	c.Start()
	srv.accept(t)
}

// Destroyed before Start, a client never connects.
func TestDestroyBeforeStart(t *testing.T) {
	srv := newFakeServer(t)
	d := drain(t)
	c := NewIRCClient(srv.config("me"), "c1", d)
	c.Destroy()
	c.Start()
	srv.noAccept(t, 200*time.Millisecond)
}

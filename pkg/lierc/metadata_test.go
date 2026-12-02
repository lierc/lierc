package lierc

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func statusMetadata(c *IRCClient) map[string]map[string]string {
	return c.ClientData().Metadata
}

func TestKeyValueSetsOthers(t *testing.T) {
	c := configClient()
	got := changed(t, handle(t, c, ":s 761 me bob avatar * :https://a/b.png"))
	if got != "" {
		t.Errorf("published %s", got)
	}
	want := map[string]map[string]string{"bob": {"avatar": "https://a/b.png"}}
	if md := statusMetadata(c); !reflect.DeepEqual(md, want) {
		t.Errorf("status Metadata %v, want %v", md, want)
	}
}

// Our own 761, after a SET or (target *) during registration, is the
// server accepting our value: it goes in the config, published with the
// line.
func TestOwnKeyValueSavesConfig(t *testing.T) {
	for _, line := range []string{
		":s 761 me me avatar * :https://a/me.png",
		":s 761 * * avatar * :https://a/me.png",
		":s 761 me ME avatar * :https://a/me.png",
	} {
		c := configClient()
		got := changed(t, handle(t, c, line))
		if want := `{"Id":"c1","Config":{"Metadata":{"avatar":"https://a/me.png"}}}`; got != want {
			t.Errorf("%s: published %s, want %s", line, got, want)
		}
		if c.Config.Metadata["avatar"] != "https://a/me.png" {
			t.Errorf("%s: config %v", line, c.Config.Metadata)
		}
		if statusMetadata(c)["me"]["avatar"] != "https://a/me.png" {
			t.Errorf("%s: status %v", line, statusMetadata(c))
		}
	}
}

func TestOwnKeyNotSetRemoves(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 761 me me avatar * :https://a/me.png")
	got := changed(t, handle(t, c, ":s 766 me me avatar :Key deleted"))
	if want := `{"Id":"c1","Config":{"Metadata":{}}}`; got != want {
		t.Errorf("published %s, want %s", got, want)
	}
	if len(c.Config.Metadata) != 0 {
		t.Errorf("config %v", c.Config.Metadata)
	}
	if _, ok := statusMetadata(c)["me"]; ok {
		t.Errorf("status %v", statusMetadata(c))
	}
}

func TestMetadataBroadcast(t *testing.T) {
	c := configClient()
	handle(t, c, ":bob!b@h METADATA bob avatar * :https://a/b2.png")
	if statusMetadata(c)["bob"]["avatar"] != "https://a/b2.png" {
		t.Fatalf("status %v", statusMetadata(c))
	}
	handle(t, c, ":bob!b@h METADATA bob avatar *")
	if _, ok := statusMetadata(c)["bob"]; ok {
		t.Errorf("status %v", statusMetadata(c))
	}
}

func TestChannelMetadata(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 761 me #a url * :https://x")
	if statusMetadata(c)["#a"]["url"] != "https://x" {
		t.Fatalf("status %v", statusMetadata(c))
	}
	// a channel we're not in isn't kept
	handle(t, c, ":s 761 me #elsewhere url * :https://y")
	if _, ok := statusMetadata(c)["#elsewhere"]; ok {
		t.Errorf("status %v", statusMetadata(c))
	}
	handle(t, c, ":me!u@h PART #a")
	if _, ok := statusMetadata(c)["#a"]; ok {
		t.Errorf("status after PART %v", statusMetadata(c))
	}
}

func TestMetadataFollowsNickAndPrune(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 761 me bob avatar * :https://a/b.png")
	handle(t, c, ":bob!b@h NICK rob")
	md := statusMetadata(c)
	if md["rob"]["avatar"] != "https://a/b.png" || md["bob"] != nil {
		t.Fatalf("after NICK %v", md)
	}
	handle(t, c, ":rob!b@h PART #a")
	handle(t, c, ":rob!b@h PART #key")
	if md := statusMetadata(c); md["rob"] != nil {
		t.Errorf("after leaving %v", md)
	}
}

func TestConfigMetadataJSON(t *testing.T) {
	b, _ := json.Marshal(IRCConfig{Host: "h"})
	if strings.Contains(string(b), "Metadata") {
		t.Errorf("%s", b)
	}
	b, _ = json.Marshal(IRCClientData{Id: "c1"})
	if strings.Contains(string(b), "Metadata") {
		t.Errorf("%s", b)
	}
}

// Our own avatar follows our nick change.
func TestOwnMetadataFollowsNick(t *testing.T) {
	fastRetries(t)
	fastKeepAlive(t)
	srv := newFakeServer(t)
	d := drain(t)
	c := newTestClient(t, d, srv.config("me"))
	fc := srv.accept(t)
	fc.register(t, "me")
	waitRegistered(t, c)

	fc.send(":s 761 me me avatar * :https://a/me.png")
	requestNick(t, c, "me2")
	fc.expect(t, "NICK me2")
	fc.send(":me!u@h NICK me2")
	eventually(t, "our avatar under me2", func() bool {
		c.RLock()
		defer c.RUnlock()
		return c.ClientData().Metadata["me2"]["avatar"] == "https://a/me.png"
	})
}

// With draft/metadata-2 acked, liercd subscribes to avatar and sets ours
// from the config before it joins, so the JOINs come with avatars.
func TestMetadataOnConnect(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	cfg := srv.config("me", "#a")
	cfg.Metadata = map[string]string{"avatar": "https://a/me.png"}
	newTestClient(t, d, cfg)
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.expect(t, "METADATA * SUB avatar bot color display-name homepage pronouns status")
	fc.expect(t, "METADATA * SET avatar :https://a/me.png")
	fc.expect(t, "JOIN #a")
}

// A server that refuses the cap gets no METADATA lines.
func TestNoMetadataWithoutCap(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	cfg := srv.config("me", "#a")
	cfg.Metadata = map[string]string{"avatar": "https://a/me.png"}
	newTestClient(t, d, cfg)
	fc := srv.accept(t)
	fc.expect(t, "CAP LS")
	fc.send(":s CAP * LS :echo-message message-tags")
	fc.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		line, err := fc.readLine()
		if err != nil {
			t.Fatal(err)
		}
		if caps, ok := strings.CutPrefix(line, "CAP REQ "); ok {
			caps = strings.TrimPrefix(caps, ":")
			if caps == "echo-message" || caps == "message-tags" {
				fc.sendf(":s CAP * ACK :%s", caps)
			} else {
				fc.sendf(":s CAP * NAK :%s", caps)
			}
		}
		if line == "CAP END" {
			break
		}
	}
	fc.welcome("me")
	for {
		line, err := fc.readLine()
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "METADATA") {
			t.Fatalf("sent %q", line)
		}
		if line == "JOIN #a" {
			break
		}
	}
	// nor a SYNC for someone joining; and, without away-notify, no WHO
	// after the NAMES
	fc.send(":me!u@h JOIN #a")
	fc.send(":bob!b@h JOIN #a")
	fc.send(":s 353 me = #a :me bob")
	fc.send(":s 366 me #a :End of NAMES")
	fc.SetReadDeadline(time.Now().Add(2500 * time.Millisecond))
	for {
		line, err := fc.readLine()
		if err != nil {
			break
		}
		if strings.HasPrefix(line, "METADATA") || strings.HasPrefix(line, "WHO") {
			t.Fatalf("sent %q", line)
		}
	}
	fc.SetReadDeadline(time.Time{})
}

// metadataWithin returns the first METADATA line the client sends within
// d, "" for none. Our sends are rate-limited, so give it time.
func (fc *fakeConn) metadataWithin(t *testing.T, d time.Duration) string {
	t.Helper()
	fc.SetReadDeadline(time.Now().Add(d))
	defer fc.SetReadDeadline(time.Time{})
	for {
		line, err := fc.readLine()
		if err != nil {
			return ""
		}
		if strings.HasPrefix(line, "METADATA") {
			return line
		}
	}
}

// The server sends a joiner the metadata of everyone in the channel, but
// not the joiner's to those already there (draft/metadata-2 only promises
// updates). So liercd asks for the keys of someone who joins when it
// doesn't share a channel with them already: nobody it knows, or someone
// back after a QUIT (a reconnect). Ours, and the members our own JOIN
// lists, come with the JOIN.
func TestMetadataSyncOnJoin(t *testing.T) {
	fastRetries(t)
	srv := newFakeServer(t)
	d := drain(t)
	newTestClient(t, d, srv.config("me", "#a", "#b"))
	fc := srv.accept(t)
	fc.register(t, "me")
	fc.expect(t, "METADATA * SUB")
	fc.expect(t, "JOIN #a")
	fc.send(":me!u@h JOIN #a")
	fc.send(":s 353 me = #a :me carol")
	fc.send(":s 366 me #a :End of NAMES")
	fc.send(":me!u@h JOIN #b")

	// sends keep their order: the first METADATA after our own JOINs
	// is bob's, so they sent none
	fc.send(":bob!b@h JOIN #a")
	if line := fc.metadataWithin(t, 5*time.Second); line != "METADATA bob SYNC" {
		t.Fatalf("sent %q, want METADATA bob SYNC", line)
	}
	// already sharing #a: nothing new to learn; carol came with our
	// JOIN; back after a QUIT she's new again
	fc.send(":bob!b@h JOIN #b")
	fc.send(":carol!c@h JOIN #b")
	fc.send(":carol!c@h QUIT :bye")
	fc.send(":carol!c@h JOIN #a")
	if line := fc.metadataWithin(t, 5*time.Second); line != "METADATA carol SYNC" {
		t.Fatalf("sent %q, want METADATA carol SYNC", line)
	}
}

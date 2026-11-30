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
}

// The server repeats our value (the reply to our SET on every connect, and
// on JOIN): only a change is published, so the config isn't rewritten.
func TestOwnKeyValueUnchangedNotPublished(t *testing.T) {
	c := configClient()
	handle(t, c, ":s 761 me me avatar * :https://a/me.png")
	if got := changed(t, handle(t, c, ":s 761 me me avatar * :https://a/me.png")); got != "" {
		t.Errorf("repeat published %s", got)
	}
	if got := changed(t, handle(t, c, ":s 766 me me avatar :Key deleted")); got == "" {
		t.Error("removal not published")
	}
	if got := changed(t, handle(t, c, ":s 766 me me avatar :Key deleted")); got != "" {
		t.Errorf("removing a missing key published %s", got)
	}
}

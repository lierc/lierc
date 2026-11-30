package lierc

import (
	"slices"
	"strings"

	"github.com/ergochat/irc-go/ircmsg"
)

// IRCv3 metadata numerics (draft/metadata-2).
const (
	rplKeyValue  = "761" // <client> <target> <key> <visibility> :<value>
	rplKeyNotSet = "766" // <client> <target> <key> :<text>
)

// metadataSubs is the metadata keys we subscribe to: the IRCv3 registry's
// (https://ircv3.net/registry), for nicks and channels alike (channels
// only define avatar and display-name). The UI shows only the avatar so
// far; the rest are kept and replayed for it all the same.
var metadataSubs = []string{"avatar", "bot", "color", "display-name", "homepage", "pronouns", "status"}

// setupMetadata, before the JOINs, subscribes to metadataSubs (so each
// JOIN brings its members' values) and sets ours from the config, which
// the server forgets when we disconnect. Only when the server acked the
// cap. c is locked.
func (c *IRCClient) setupMetadata() {
	if _, ok := c.ackedCaps()[CAP_METADATA]; !ok {
		return
	}
	c.Send("METADATA * SUB " + strings.Join(metadataSubs, " "))
	keys := make([]string, 0, len(c.Config.Metadata))
	for k := range c.Config.Metadata {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		c.Send("METADATA * SET " + k + " :" + c.Config.Metadata[k])
	}
}

// onKeyValue handles 761, a key's value: the reply to our SET, or another
// target's value when we join a channel or ask for it.
func (c *IRCClient) onKeyValue(m ircmsg.Message, e *effects) {
	if len(m.Params) < 5 {
		return
	}
	c.setMetadata(m.Params[1], m.Params[2], m.Params[4], true, e)
}

// onKeyNotSet handles 766: the reply to removing one of our keys.
func (c *IRCClient) onKeyNotSet(m ircmsg.Message, e *effects) {
	if len(m.Params) < 3 {
		return
	}
	c.setMetadata(m.Params[1], m.Params[2], "", false, e)
}

// onMetadata handles METADATA <target> <key> <visibility> [:<value>], a
// change by someone else; without a value the key was removed.
func (c *IRCClient) onMetadata(m ircmsg.Message, e *effects) {
	if len(m.Params) < 3 {
		return
	}
	value, set := "", false
	if len(m.Params) > 3 {
		value, set = m.Params[3], true
	}
	c.setMetadata(m.Params[0], m.Params[1], value, set, e)
}

// setMetadata sets (or removes) target's key. A channel's is kept only
// while we're in it. Ours (our nick, or * during registration) is the
// server accepting what we set, so it also goes in the config, published
// with the line. c is locked.
func (c *IRCClient) setMetadata(target, key, value string, set bool, e *effects) {
	if c.isChannelName(target) {
		channel, ok := c.Channels[strings.ToLower(target)]
		if !ok {
			return
		}
		channel.Metadata = setKey(channel.Metadata, key, value, set)
		return
	}
	own := target == "*" || strings.EqualFold(target, c.currentNick())
	if own {
		target = c.currentNick()
	}
	p := c.personFor(target)
	p.Metadata = setKey(p.Metadata, key, value, set)
	// the server repeats ours (the reply to our SET on every connect):
	// only a change is saved
	if own {
		old, had := c.Config.Metadata[key]
		if set && had && old == value || !set && !had {
			return
		}
		c.Config.Metadata = setKey(c.Config.Metadata, key, value, set)
		c.configChanged(e, "Metadata")
	}
}

// setKey sets or deletes key in m, making m if needed.
func setKey(m map[string]string, key, value string, set bool) map[string]string {
	if !set {
		delete(m, key)
		return m
	}
	if m == nil {
		m = map[string]string{}
	}
	m[key] = value
	return m
}

// metadataData is the status's Metadata: each nick's and channel's keys,
// by target; nil when there are none. c is locked.
func (c *IRCClient) metadataData() map[string]map[string]string {
	var out map[string]map[string]string
	add := func(target string, md map[string]string) {
		if len(md) == 0 {
			return
		}
		if out == nil {
			out = map[string]map[string]string{}
		}
		cp := make(map[string]string, len(md))
		for k, v := range md {
			cp[k] = v
		}
		out[target] = cp
	}
	for nick, p := range c.people {
		add(nick, p.Metadata)
	}
	for _, channel := range c.Channels {
		add(channel.Name, channel.Metadata)
	}
	return out
}

// isChannelName reports whether name starts with one of the server's
// channel prefixes (ISUPPORT CHANTYPES, # and & when it hasn't said).
// c is locked.
func (c *IRCClient) isChannelName(name string) bool {
	types := "#&"
	if t, ok := c.isupport()["CHANTYPES"]; ok {
		types = t
	}
	return name != "" && strings.IndexByte(types, name[0]) != -1
}

package lierc

import (
	"strings"

	"github.com/ergochat/irc-go/ircmsg"
)

// RecordAway notes a line sent through liercd (/raw): an AWAY's message
// (empty for a bare one) waits for the server to confirm it (onNowAway,
// onUnAway), then it's saved in the config, so it's set again on every
// connect. Whose away it is (the user's, or lierc-api's auto-away) is for
// the sender to tell by the message. A refused AWAY saves nothing.
func (c *IRCClient) RecordAway(line string) {
	m, err := ircmsg.ParseLine(line)
	if err != nil || !strings.EqualFold(m.Command, "AWAY") {
		return
	}
	message := ""
	if len(m.Params) > 0 {
		message = m.Params[0]
	}
	c.Lock()
	c.pendingAway = &message
	c.Unlock()
}

// saveAway saves message (empty: not away) as the config's away, publishing
// the change with the line being handled. c is locked.
func (c *IRCClient) saveAway(message string, e *effects) {
	if c.Config.Away != message {
		c.Config.Away = message
		c.configChanged(e, "Away")
	}
}

// whoMaxMembers is the most members a channel can have for liercd to WHO it
// after joining: a WHO reply is a line per member, all at once, and a big
// one can overflow the server's send queue for us (ergo's max-sendq is
// 96k), which drops the connection.
const whoMaxMembers = 500

// onWhoReply handles 352, a plain WHO reply, ours or the user's:
// <me> <channel> <user> <host> <server> <nick> <flags> :<hops> <realname>.
// Its flags give away (G), bot (B) and registered (r); it also gives the
// person's user@host. Only for nicks we share a channel with.
func (c *IRCClient) onWhoReply(m ircmsg.Message, e *effects) {
	if len(m.Params) < 7 {
		return
	}
	nick, flags := m.Params[5], m.Params[6]
	if !c.knows(nick) {
		return
	}
	p := c.personFor(nick)
	p.Away = strings.HasPrefix(flags, "G")
	p.Bot = strings.Contains(flags, "B")
	p.Registered = strings.Contains(flags, "r")
	if m.Params[2] != "" && m.Params[3] != "" {
		p.Userhost = m.Params[2] + "@" + m.Params[3]
	}
}

// onAway handles AWAY (away-notify): with a message, away; bare, back.
func (c *IRCClient) onAway(m ircmsg.Message, e *effects) {
	nick := m.Nick()
	if !c.knows(nick) {
		return
	}
	c.personFor(nick).Away = len(m.Params) > 0
}

// onNowAway handles 306, we're now away: the pending AWAY's message is
// saved (none pending: liercd restoring the saved one, which stays).
func (c *IRCClient) onNowAway(m ircmsg.Message, e *effects) {
	c.personFor(c.currentNick()).Away = true
	if c.pendingAway != nil && *c.pendingAway != "" {
		c.saveAway(*c.pendingAway, e)
	}
	c.pendingAway = nil
}

// onUnAway handles 305, we're back: no away saved.
func (c *IRCClient) onUnAway(m ircmsg.Message, e *effects) {
	c.personFor(c.currentNick()).Away = false
	c.saveAway("", e)
	c.pendingAway = nil
}

// flagsData is the status's Flags: each person's set flags, away (G), bot
// (B), registered (r), in that order; nil when nobody has any. c is locked.
func (c *IRCClient) flagsData() map[string]string {
	var out map[string]string
	for nick, p := range c.people {
		f := ""
		if p.Away {
			f += "G"
		}
		if p.Bot {
			f += "B"
		}
		if p.Registered {
			f += "r"
		}
		if f == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[nick] = f
	}
	return out
}

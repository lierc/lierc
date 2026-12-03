package lierc

import (
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircmsg"
	"golang.org/x/time/rate"
)

// ctcpVersion is our answer to CTCP VERSION.
const ctcpVersion = "relaychat"

// CTCP answers go through the send queue, with the user's own lines, so
// a flood of requests gets ctcpBurst answers and then one per
// ctcpInterval; the rest go unanswered.
const (
	ctcpBurst    = 2
	ctcpInterval = 10 * time.Second
)

func newCTCPLimiter() *rate.Limiter {
	return rate.NewLimiter(rate.Every(ctcpInterval), ctcpBurst)
}

// answerCTCP answers a CTCP VERSION in PRIVMSG m, to us or to a channel,
// with a NOTICE to its sender. Our own (echoed) requests and ones without
// a nick!user@host sender go unanswered. c is locked.
func (c *IRCClient) answerCTCP(m ircmsg.Message) {
	if len(m.Params) < 2 || !strings.Contains(m.Source, "!") {
		return
	}
	text := strings.TrimSuffix(m.Params[1], "\x01")
	if text != "\x01VERSION" {
		return
	}
	nick := m.Nick()
	if strings.EqualFold(nick, c.currentNick()) || !c.ctcpLimit.Allow() {
		return
	}
	c.Send("NOTICE " + nick + " :\x01VERSION " + ctcpVersion + "\x01")
}

package lierc

import (
	"strings"

	"github.com/ergochat/irc-go/ircmsg"
)

// person is what we know about a nick we share a channel with (or our
// own): its user@host, from NAMES under userhost-in-names or the prefix
// of its lines, and its metadata, from 761 and METADATA lines.
type person struct {
	Userhost string
	Metadata map[string]string
	// from WHO replies (presence.go) and AWAY lines: away, a bot, a
	// registered/identified nick
	Away, Bot, Registered bool
}

// splitUserhost splits a NAMES entry (its mode prefix already taken off)
// into the nick and the user@host after its "!", "" when there's none.
func splitUserhost(entry string) (nick, userhost string) {
	nick, userhost, _ = strings.Cut(entry, "!")
	return nick, userhost
}

// personFor is nick's entry, created if there's none. c is locked.
func (c *IRCClient) personFor(nick string) *person {
	if c.people == nil {
		c.people = map[string]*person{}
	}
	p, ok := c.people[nick]
	if !ok {
		p = &person{}
		c.people[nick] = p
	}
	return p
}

// renamePerson moves old's entry to new, for a NICK. c is locked.
func (c *IRCClient) renamePerson(old, new string) {
	if p, ok := c.people[old]; ok {
		delete(c.people, old)
		c.people[new] = p
	}
}

// prunePerson drops nick's entry once it's in none of our channels;
// ours is never dropped. c is locked.
func (c *IRCClient) prunePerson(nick string) {
	if _, ok := c.people[nick]; !ok || nick == c.currentNick() {
		return
	}
	for _, channel := range c.Channels {
		if _, ok := channel.Nicks[nick]; ok {
			return
		}
	}
	delete(c.people, nick)
}

// leaveChannel forgets the channel name (lowercased) after our PART or
// a KICK of us, and the people we no longer share a channel with. c is
// locked.
func (c *IRCClient) leaveChannel(name string) {
	channel, ok := c.Channels[name]
	delete(c.Channels, name)
	if !ok {
		return
	}
	for nick := range channel.Nicks {
		c.prunePerson(nick)
	}
}

// learnUserhost records the user@host of m's prefix, for a nick we have
// an entry for or share a channel with. c is locked.
func (c *IRCClient) learnUserhost(m ircmsg.Message) {
	nuh, err := m.NUH()
	if err != nil || nuh.User == "" || nuh.Host == "" {
		return
	}
	if !c.knows(nuh.Name) {
		return
	}
	c.personFor(nuh.Name).Userhost = nuh.User + "@" + nuh.Host
}

// knows reports whether nick has an entry or shares a channel with us.
// c is locked.
func (c *IRCClient) knows(nick string) bool {
	if _, ok := c.people[nick]; ok {
		return true
	}
	for _, channel := range c.Channels {
		if _, ok := channel.Nicks[nick]; ok {
			return true
		}
	}
	return false
}

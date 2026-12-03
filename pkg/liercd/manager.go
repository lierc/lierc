package liercd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"os"
	"runtime/pprof"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/irc-go/ircmsg"

	"github.com/lierc/lierc/pkg/ircwire"
	"github.com/lierc/lierc/pkg/lierc"
)

// A Queue takes events to publish on an NSQ topic; Publisher is one.
// Enqueue mustn't block.
type Queue interface {
	Enqueue(topic string, v interface{})
}

// ClientManager runs the clients and is their lierc.Sink: what they
// publish goes on queue.
type ClientManager struct {
	Clients map[string]*lierc.IRCClient
	sync.RWMutex
	queue Queue
}

// Message queues a client's line on the chats topic; NICK and QUIT come
// here too, with their channels, and a line that changed the config
// carries the change.
func (m *ClientManager) Message(e *ircwire.IRCClientMessage) {
	m.queue.Enqueue("chats", e)
}

// Status queues a client's status as a 000 line on the chats topic, which
// the logger stores in the status panel's history, with the state as its
// Status, which the stream server sends to the owner's tabs as
// connection:connect or connection:disconnect.
func (m *ClientManager) Status(s *lierc.IRCClientStatus) {
	if line := m.StatusLine(s); line != nil {
		line.Status = &ircwire.ConnectionStatus{Connected: s.Connected}
		m.queue.Enqueue("chats", line)
	}
}

func (m *ClientManager) Shutdown() {
	var wg = &sync.WaitGroup{}

	var timer = time.AfterFunc(3*time.Second, func() {
		fmt.Fprintf(os.Stderr, "Failed to gracefully close all connections.")
		os.Exit(1)
	})

	for _, c := range m.Clients {
		wg.Add(1)
		go func() {
			c.Destroy()
			wg.Done()
		}()
	}

	wg.Wait()
	timer.Stop()
	fmt.Fprintf(os.Stderr, "Exited cleanly")
}

// NewClientManager is a manager whose clients publish to queue.
func NewClientManager(queue Queue) *ClientManager {
	m := &ClientManager{
		Clients: make(map[string]*lierc.IRCClient),
		queue:   queue,
	}

	return m
}

func (m *ClientManager) GetClient(uuid string) (*lierc.IRCClient, error) {
	m.RLock()
	defer m.RUnlock()

	if c, ok := m.Clients[uuid]; ok {
		return c, nil
	}

	log.Printf("[Manager] missing c %s", uuid)
	return nil, errors.New("Missing c")
}

func (m *ClientManager) AddClient(c *lierc.IRCClient) {
	m.Lock()
	defer m.Unlock()
	m.Clients[c.Id] = c
}

func (m *ClientManager) RemoveClient(c *lierc.IRCClient) {
	m.Lock()
	defer m.Unlock()
	delete(m.Clients, c.Id)
}

// StatusLine is the status as a line for the status panel:
// ":<host> 000 <nick> :<message>", with * for the nick before there is
// one. The UI shows a numeric without its first parameter, so it reads as
// the message.
func (m *ClientManager) StatusLine(s *lierc.IRCClientStatus) *ircwire.IRCClientMessage {
	nick := s.Nick
	if nick == "" {
		nick = "*"
	}
	var line = fmt.Sprintf(":%s 000 %s :%s", s.Host, nick, s.Message)
	message, err := ircwire.ParseIRCMessage(line)
	if err != nil {
		log.Printf("[Manager] unparseable event %q: %v", line, err)
		return nil
	}

	return &ircwire.IRCClientMessage{
		Id:      s.Id,
		Message: message,
	}
}

func (m *ClientManager) PrivmsgEvent(c *lierc.IRCClient, line string) *ircwire.IRCClientMessage {
	message, err := ircwire.ParseIRCMessage(":" + c.Source() + " " + line)

	if err != nil {
		log.Printf("[Manager] unparseable event %q: %v", line, err)
		return nil
	}

	return &ircwire.IRCClientMessage{
		Id:      c.Id,
		Message: message,
	}
}

func (m *ClientManager) HandleCommand(w http.ResponseWriter, r *http.Request) {
	log.Print("[HTTP] " + r.Method + " " + r.URL.Path)
	parts := strings.SplitN(r.URL.Path, "/", 3)

	if r.URL.Path == "/state" {
		pprof.Lookup("goroutine").WriteTo(os.Stdout, 1)
		io.WriteString(w, "ok")
		return
	}

	if r.URL.Path == "/portmap" {
		m.RLock()
		defer m.RUnlock()

		portmap := make([][]string, 0)

		// user, local port, remote port, server ip. identd reads the
		// first three, and the ip when it's there, so new fields go on
		// the end
		for _, c := range m.Clients {
			if user, local, remote, remoteIP, ok := c.PortMap(); ok {
				portmap = append(portmap, []string{user, local, remote, remoteIP})
			}
		}

		json, _ := json.Marshal(portmap)
		io.WriteString(w, string(json))
		return
	}

	if len(parts) < 3 {
		io.WriteString(w, "Invalid request")
		return
	}

	id := parts[1]
	action := parts[2]

	switch action {
	case "create":
		decoder := json.NewDecoder(r.Body)
		config := lierc.IRCConfig{}
		err := decoder.Decode(&config)

		if err != nil {
			log.Printf("%v", err)
			http.Error(w, "nok", http.StatusBadRequest)
			return
		}

		exists, _ := m.GetClient(id)
		if exists != nil {
			log.Printf("[Manager] adding c failed, %s", exists.Id)
			http.Error(w, "nok", http.StatusBadRequest)
			return
		}

		c := lierc.NewIRCClient(&config, id, m)

		log.Printf("[Manager] adding c %s", c.Id)
		// listed before it connects: the server asks identd about the
		// connection as soon as it accepts it, and identd reads the
		// portmap; one not listed yet is answered NO-USER
		m.AddClient(c)
		c.Start()

		io.WriteString(w, "ok")

	case "destroy":
		c, err := m.GetClient(id)

		if err != nil {
			http.Error(w, "nok", http.StatusNotFound)
			return
		}

		log.Printf("Destroying c")
		c.Destroy()
		m.RemoveClient(c)

		log.Printf("[Manager] destroyed c %s", id)
		io.WriteString(w, "ok")

	case "raw":
		c, err := m.GetClient(id)

		if err != nil {
			http.Error(w, "nok", http.StatusNotFound)
			return
		}

		raw, err := ioutil.ReadAll(r.Body)

		if err != nil {
			http.Error(w, "nok", http.StatusNotFound)
			return
		}

		line, ok := rawLine(raw)
		if !ok {
			http.Error(w, "A line can't contain a line break", http.StatusBadRequest)
			return
		}
		if err := checkRaw(line); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// nothing from the user goes to the server until the connection
		// is set up: before then the server would refuse most of it
		// (451), and we couldn't tell whether it will echo a message or
		// save a nick change it confirms
		if !c.IsRegistered() {
			http.Error(w, notRegistered, http.StatusConflict)
			return
		}

		// before sending, so the server's reply can't arrive first
		if nick, ok := requestedNick(line); ok {
			c.RequestNick(nick)
		}
		// an away is saved, to set again on every connect (its change
		// rides on the 306)
		c.RecordAway(line)
		// also before sending: a connection that drops after the send
		// no longer knows its caps
		echoAcked := c.CapEnabled("echo-message")
		queued := c.Send(line)

		if shouldEcho(line, queued, echoAcked) {
			if event := m.PrivmsgEvent(c, line); event != nil {
				event.Message.Prefix.Self = true
				m.Message(event)
			}
		}

	case "status":
		c, err := m.GetClient(id)

		if err != nil {
			http.Error(w, "nok", http.StatusNotFound)
			return
		}

		// the handlers change channels and config with c locked
		c.RLock()
		json, _ := json.Marshal(c.ClientData())
		c.RUnlock()
		io.WriteString(w, string(json))
	}
}

// rawLine is a raw body from the API as one IRC line: a trailing line
// ending is dropped, and ok is false if a CR or LF is left, since the
// line would go out as more than one.
func rawLine(body []byte) (line string, ok bool) {
	line = strings.TrimRight(string(body), "\r\n")
	return line, !strings.ContainsAny(line, "\r\n")
}

// rawLimit is the most bytes a raw line's message may have, its line
// ending included and its tags not: IRC's 512. The tags have their own
// client limit, 4094 bytes (ircmsg.MaxlenClientTagData).
const rawLimit = 512

// liercdCommands are the commands liercd sends itself, to register and
// negotiate caps. One from the API would change state behind liercd's
// back (a cap it thinks it has, its login), so it's refused.
var liercdCommands = map[string]bool{
	"CAP":          true,
	"AUTHENTICATE": true,
	"PASS":         true,
	"USER":         true,
}

// checkRaw is why a raw line from the API can't be sent, for the user, or
// nil: it must parse as an IRC line, without a NUL, within IRC's length
// limits, and not be one of liercdCommands. A server could cut a long
// line short or drop the connection over a bad one; this says so first.
func checkRaw(line string) error {
	m, err := ircmsg.ParseLineStrict(line, true, rawLimit)
	switch {
	case errors.Is(err, ircmsg.ErrorBodyTooLong):
		return fmt.Errorf("The line is too long for IRC (over %d bytes)", rawLimit-2)
	case errors.Is(err, ircmsg.ErrorTagsTooLong):
		return fmt.Errorf("The line's tags are too long for IRC (over %d bytes)", ircmsg.MaxlenClientTagData)
	case errors.Is(err, ircmsg.ErrorLineContainsBadChar):
		return errors.New("The line contains a character IRC doesn't allow")
	case err != nil:
		return errors.New("That isn't a valid IRC line")
	}
	if liercdCommands[m.Command] {
		return fmt.Errorf("%s can't be sent: relaychat handles it", m.Command)
	}
	return nil
}

// requestedNick is the nick a raw NICK line asks for, after any tags
// and prefix.
func requestedNick(line string) (string, bool) {
	m, err := ircwire.ParseIRCMessage(line)
	if err != nil || m.Command != "NICK" || len(m.Params) < 1 {
		return "", false
	}
	nick := strings.TrimSpace(m.Params[0])
	return nick, nick != ""
}

// notRegistered is the error for a line sent before the connection is
// set up. lierc-api shows it to the user as it is.
const notRegistered = "Not connected yet, try again in a moment"

// command is a raw line's command, uppercased, after any tags and
// prefix; "" if the line doesn't parse.
func command(line string) string {
	m, err := ircwire.ParseIRCMessage(line)
	if err != nil {
		return ""
	}
	return m.Command
}

// isMessage reports whether a raw line is a PRIVMSG or NOTICE.
func isMessage(line string) bool {
	cmd := command(line)
	return cmd == "PRIVMSG" || cmd == "NOTICE"
}

// shouldEcho reports whether a raw line from the API is echoed back as our
// own message: a PRIVMSG or NOTICE that was queued for the server, which
// won't echo it (echo-message not acked). A line dropped while
// disconnected was never sent, so it isn't echoed.
func shouldEcho(line string, queued, echoAcked bool) bool {
	return queued && isMessage(line) && !echoAcked
}

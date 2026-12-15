// Package broker is the system's link to the site's message broker, the one
// package that uses the MQTT client library: the Go standard library has no
// MQTT client (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS). Every subscription
// goes through one intake, which marks each message the broker delivers as
// retained or redelivered as replayed, so nothing stored before the system
// started is taken for a reading or a command issued while it runs
// (OBL-SAFETY-001.C14, REQ-FRESHNESS-001.C2). The session starts clean on
// every connection, so nothing queued for an earlier one is delivered.
package broker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// Message is one message the broker delivered.
type Message struct {
	Topic   string
	Payload []byte
	// Replayed is set when the broker delivered it as retained or as a
	// redelivery: it was published before this subscription, maybe before
	// the system started, so it is never taken for a current one.
	Replayed bool
}

// Options are how a link connects.
type Options struct {
	// URL is the broker's address (tcp://host:port or ssl://host:port).
	URL                string
	Username, Password string
	// ClientID names the connection to the broker.
	ClientID string
	// Topics are subscribed on every connection, a reconnection included.
	Topics []string
	// Retry is how long the link waits between attempts to connect again;
	// zero for a default.
	Retry time.Duration
	// KeepAlive is how often the link proves itself alive to the broker; zero
	// for a default. The broker publishes the will once it has heard nothing
	// for one and a half times it.
	KeepAlive time.Duration
	// Will, where set, is published by the broker, retained, when the
	// connection ends without a clean disconnect.
	Will *Will
	// OnConnect, where set, is told each time a connection is established and
	// its topics are subscribed, from the client library's own goroutine. It
	// must only hand off and return.
	OnConnect func()
	// Log is where each failed attempt to connect, each lost connection and
	// each failed subscription is reported; nil for nowhere.
	Log io.Writer
}

// Will is the message the broker publishes for the link when it is lost
// without a clean disconnect.
type Will struct {
	Topic   string
	Payload []byte
	Retain  bool
}

// Link is a connection to the broker, kept up until it is closed.
type Link struct {
	c mqtt.Client

	mu      sync.Mutex
	idle    *sync.Cond // signalled when a handler call ends
	running int        // handler calls in flight
	handled func(Message)
	closed  bool

	subscribed atomic.Bool // the current connection's topics are subscribed
}

// Subscribed reports whether the link is connected and its topics are
// subscribed.
func (l *Link) Subscribed() bool { return l.subscribed.Load() }

// Connected reports whether the link has a connection to the broker now.
func (l *Link) Connected() bool { return l.c.IsConnectionOpen() }

// ErrNotConnected is what [Link.Publish] gives while the link has no
// connection: nothing is queued for a later one, so a message is never
// delivered late.
var ErrNotConnected = errors.New("not connected to the broker")

// Publish publishes one message and waits at most wait for the broker to
// acknowledge it; it never queues one for a later connection. It is for a
// publisher's own goroutine, never for a caller that must not wait.
func (l *Link) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	if !l.c.IsConnectionOpen() {
		return ErrNotConnected
	}
	tok := l.c.Publish(topic, qos, retain, payload)
	if !tok.WaitTimeout(wait) {
		return errors.New("the broker did not acknowledge in time")
	}
	return tok.Error()
}

// failedAttempts reports the client library's failed attempts to connect,
// which it records below the level it reports errors at, and every error.
type failedAttempts struct{ slog.Handler }

func (f failedAttempts) Enabled(_ context.Context, lv slog.Level) bool { return lv >= slog.LevelDebug }

func (f failedAttempts) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn || strings.HasPrefix(r.Message, "Connect failed") || strings.HasPrefix(r.Message, "Reconnect failed") {
		return f.Handler.Handle(ctx, r)
	}
	return nil
}

func (f failedAttempts) WithAttrs(a []slog.Attr) slog.Handler {
	return failedAttempts{f.Handler.WithAttrs(a)}
}

func (f failedAttempts) WithGroup(n string) slog.Handler {
	return failedAttempts{f.Handler.WithGroup(n)}
}

// qos is the quality of service subscriptions ask for: at least once, so a
// message the broker resends is marked as a redelivery.
const qos = 1

// Connect connects to the broker and keeps the connection up, reconnecting
// when it is lost, until [Link.Close]. Each message on a subscribed topic is
// handed to handle through the one intake. handle must not call [Link.Close].
// A broker that cannot be reached at the start is treated as one lost later:
// Connect returns at once and the link keeps trying (REQ-FRESHNESS-001.C2: no
// reading arrives meanwhile, so each is stale).
func Connect(o Options, handle func(Message)) (*Link, error) {
	if handle == nil {
		return nil, errors.New("no handler for the broker's messages")
	}
	retry := o.Retry
	if retry <= 0 {
		retry = 5 * time.Second
	}
	keepAlive := o.KeepAlive
	if keepAlive <= 0 {
		keepAlive = 30 * time.Second
	}
	l := &Link{handled: handle}
	l.idle = sync.NewCond(&l.mu)
	logw := o.Log
	if logw == nil {
		logw = io.Discard
	}
	lg := slog.New(failedAttempts{slog.NewTextHandler(logw, &slog.HandlerOptions{Level: slog.LevelDebug})})
	opts := mqtt.NewClientOptions()
	if o.Will != nil {
		opts.SetBinaryWill(o.Will.Topic, o.Will.Payload, qos, o.Will.Retain)
	}
	opts.
		AddBroker(o.URL).
		SetClientID(o.ClientID).
		SetUsername(o.Username).
		SetPassword(o.Password).
		SetCleanSession(true).
		SetOrderMatters(true).
		SetKeepAlive(keepAlive).
		SetConnectTimeout(10 * time.Second).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetLogger(lg).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			l.subscribed.Store(false)
			lg.Warn("the broker connection was lost; reconnecting", "error", err)
		}).
		SetConnectRetryInterval(retry).
		SetMaxReconnectInterval(retry).
		SetOnConnectHandler(func(c mqtt.Client) {
			// Every connection starts a clean session, so every topic is
			// subscribed afresh; the broker sends each retained message
			// again, and the intake marks it replayed.
			var err error
			if len(o.Topics) > 0 {
				filters := map[string]byte{}
				for _, t := range o.Topics {
					filters[t] = qos
				}
				tok := c.SubscribeMultiple(filters, l.intake)
				if tok.WaitTimeout(15 * time.Second) {
					err = tok.Error()
					// A topic the broker refuses (an access rule, say) is
					// not an error to the client library: it is a refusal
					// code in the acknowledgement, named here.
					if st, ok := tok.(*mqtt.SubscribeToken); err == nil && ok {
						for t, code := range st.Result() {
							if code == 0x80 {
								err = errors.Join(err, fmt.Errorf("the broker refused topic %q", t))
							}
						}
					}
				} else {
					err = errors.New("no answer")
				}
			}
			if err != nil {
				lg.Warn("cannot subscribe at the broker", "error", err)
				return
			}
			l.subscribed.Store(true)
			if o.OnConnect != nil {
				o.OnConnect()
			}
		})
	l.c = mqtt.NewClient(opts)
	// With connect-retry the token completes only once connected, so it is not
	// waited on: the attempts go on, and are reported, in the background.
	l.c.Connect()
	return l, nil
}

// intake is the one intake every subscription goes through.
func (l *Link) intake(_ mqtt.Client, m mqtt.Message) {
	msg := FromClient(m)
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	h := l.handled
	l.running++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.running--
		l.mu.Unlock()
		l.idle.Broadcast()
	}()
	h(msg)
}

// FromClient is the client library's message as the intake hands it on:
// retained and redelivered messages are marked replayed.
func FromClient(m mqtt.Message) Message {
	return Message{Topic: m.Topic(), Payload: append([]byte(nil), m.Payload()...), Replayed: m.Retained() || m.Duplicate()}
}

// Close disconnects; no handler call starts after it returns, and none is
// still running. A handler must not call Close: it would wait for itself.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.c.Disconnect(250)
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.running > 0 {
		l.idle.Wait()
	}
}

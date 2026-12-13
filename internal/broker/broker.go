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
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"sync"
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
}

// Link is a connection to the broker, kept up until it is closed.
type Link struct {
	c mqtt.Client

	mu      sync.Mutex
	idle    *sync.Cond // signalled when a handler call ends
	handled func(Message)
	closed  bool
	running map[uint64]int // handler calls in flight, by goroutine
}

// qos is the quality of service subscriptions ask for: at least once, so a
// message the broker resends is marked as a redelivery.
const qos = 1

// Connect connects to the broker and keeps the connection up, reconnecting
// when it is lost, until [Link.Close]. Each message on a subscribed topic is
// handed to handle through the one intake. It returns once the first
// connection is made and subscribed, or fails.
func Connect(o Options, handle func(Message)) (*Link, error) {
	if handle == nil {
		return nil, errors.New("no handler for the broker's messages")
	}
	retry := o.Retry
	if retry <= 0 {
		retry = 5 * time.Second
	}
	l := &Link{handled: handle, running: map[uint64]int{}}
	l.idle = sync.NewCond(&l.mu)
	subscribed := make(chan error, 1)
	opts := mqtt.NewClientOptions().
		AddBroker(o.URL).
		SetClientID(o.ClientID).
		SetUsername(o.Username).
		SetPassword(o.Password).
		SetCleanSession(true).
		SetOrderMatters(true).
		SetKeepAlive(30 * time.Second).
		SetConnectTimeout(10 * time.Second).
		SetAutoReconnect(true).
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
				} else {
					err = errors.New("no answer")
				}
			}
			select {
			case subscribed <- err:
			default:
			}
		})
	l.c = mqtt.NewClient(opts)
	tok := l.c.Connect()
	if !tok.WaitTimeout(15 * time.Second) {
		l.c.Disconnect(0)
		return nil, fmt.Errorf("cannot connect to the broker at %s: no answer", o.URL)
	}
	if err := tok.Error(); err != nil {
		return nil, fmt.Errorf("cannot connect to the broker at %s: %w", o.URL, err)
	}
	// The first connection's subscriptions are in place before it returns.
	if err := <-subscribed; err != nil {
		l.Close()
		return nil, fmt.Errorf("cannot subscribe at the broker at %s: %w", o.URL, err)
	}
	return l, nil
}

// intake is the one intake every subscription goes through.
func (l *Link) intake(_ mqtt.Client, m mqtt.Message) {
	msg := FromClient(m)
	id := goroutineID()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	h := l.handled
	l.running[id]++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if l.running[id]--; l.running[id] == 0 {
			delete(l.running, id)
		}
		l.mu.Unlock()
		l.idle.Broadcast()
	}()
	h(msg)
}

// goroutineID is the calling goroutine's number, which lets Close tell a
// handler that calls it from the handlers it must wait for.
func goroutineID() uint64 {
	var buf [32]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseUint(string(b), 10, 64)
	return id
}

// FromClient is the client library's message as the intake hands it on:
// retained and redelivered messages are marked replayed.
func FromClient(m mqtt.Message) Message {
	return Message{Topic: m.Topic(), Payload: append([]byte(nil), m.Payload()...), Replayed: m.Retained() || m.Duplicate()}
}

// Close disconnects; no handler call starts after it returns, and none is
// still running, except the one that called Close itself, which cannot wait
// for itself.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.c.Disconnect(250)
	self := goroutineID()
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.running) > 1 || len(l.running) == 1 && l.running[self] == 0 {
		l.idle.Wait()
	}
}

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// rpc is JSON-RPC, one message per line, as Codex's app-server and the Agent Client Protocol speak it.
type rpc struct {
	p         *proc
	versioned bool // Codex leaves out "jsonrpc":"2.0"
	onNotify  func(method string, params json.RawMessage)
	onAsk     func(id json.RawMessage, method string, params json.RawMessage)
	onTooLong func()

	mu    sync.Mutex
	next  int
	waits map[string]chan rpcMsg
	over  chan struct{} // closed when the program has ended
}

type rpcMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e *rpcError) Error() string {
	if len(e.Data) > 0 && string(e.Data) != "null" {
		return e.Message + " " + string(e.Data)
	}
	return e.Message
}

func newRPC(p *proc, versioned bool) *rpc {
	return &rpc{p: p, versioned: versioned, waits: map[string]chan rpcMsg{}, over: make(chan struct{})}
}

// read handles messages in order until the program ends. A reply is handed over only after everything that came
// before it has been dealt with.
func (c *rpc) read() {
	defer close(c.over)
	c.p.messages(func(line []byte) {
		var m rpcMsg
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch {
		case m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null":
			c.onAsk(m.ID, m.Method, m.Params)
		case m.Method != "":
			c.onNotify(m.Method, m.Params)
		default:
			c.answered(m)
		}
	}, c.lost)
}

func (c *rpc) answered(m rpcMsg) {
	c.mu.Lock()
	w := c.waits[string(m.ID)]
	delete(c.waits, string(m.ID))
	c.mu.Unlock()
	if w != nil {
		w <- m
	}
}

func (c *rpc) write(m map[string]any) error {
	if c.versioned {
		m["jsonrpc"] = "2.0"
	}
	return c.p.send(m)
}

var (
	errEnded = errors.New("the program ended")
	errSlow  = errors.New("the program did not answer in time")
)

// call sends a request and waits for its reply. within 0 means as long as it takes.
func (c *rpc) call(method string, params, into any, within time.Duration) error {
	c.mu.Lock()
	c.next++
	id := fmt.Sprint(c.next)
	w := make(chan rpcMsg, 1)
	c.waits[id] = w
	c.mu.Unlock()
	if err := c.write(map[string]any{"id": json.RawMessage(id), "method": method, "params": params}); err != nil {
		return errEnded
	}
	var late <-chan time.Time
	if within > 0 {
		t := time.NewTimer(within)
		defer t.Stop()
		late = t.C
	}
	select {
	case m := <-w:
		if m.Error != nil {
			return m.Error
		}
		if into != nil {
			return json.Unmarshal(m.Result, into)
		}
		return nil
	case <-c.over:
		return errEnded
	case <-late:
		return errSlow
	}
}

func (c *rpc) notify(method string, params any) error {
	return c.write(map[string]any{"method": method, "params": params})
}

func (c *rpc) reply(id json.RawMessage, result any) {
	c.write(map[string]any{"id": id, "result": result})
}

func (c *rpc) refuse(id json.RawMessage) {
	c.write(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "not supported"}})
}

// queue holds messages for an agent whose turn is still running.
type queue struct {
	mu     sync.Mutex
	texts  []string
	closed bool
}

func (q *queue) add(t string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrNotLive
	}
	q.texts = append(q.texts, t)
	return nil
}

// take returns everything waiting. When nothing is, it closes the queue, so no message can slip in unseen.
func (q *queue) take() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := q.texts
	q.texts = nil
	q.closed = len(t) == 0
	return t
}

func (q *queue) close() { q.mu.Lock(); q.closed = true; q.mu.Unlock() }

package agentproto

import (
	"context"
	"sync"

	"github.com/coder/websocket"
)

// WSTransport carries frames over a WebSocket (binary messages).
type WSTransport struct {
	C   *websocket.Conn
	Ctx context.Context
	mu  sync.Mutex
}

func NewWS(ctx context.Context, c *websocket.Conn) *WSTransport {
	c.SetReadLimit(maxMessage)
	return &WSTransport{C: c, Ctx: ctx}
}

// helloLimit bounds what a peer that has not been admitted yet can make the
// hub hold in memory: anyone who reaches /api/v1/agent/ws can send a hello,
// and a real one is a few KB.
const helloLimit = 64 << 10

// NewHubWS is NewWS for the hub: messages above helloLimit end the connection
// until Admit.
func NewHubWS(ctx context.Context, c *websocket.Conn) *WSTransport {
	c.SetReadLimit(helloLimit)
	return &WSTransport{C: c, Ctx: ctx}
}

// Admit lifts the limit once the hub has accepted the agent.
func (t *WSTransport) Admit() { t.C.SetReadLimit(maxMessage) }

func (t *WSTransport) ReadMessage() ([]byte, error) {
	_, b, err := t.C.Read(t.Ctx)
	return b, err
}

func (t *WSTransport) WriteMessage(b []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.C.Write(t.Ctx, websocket.MessageBinary, b)
}

func (t *WSTransport) Close() error { return t.C.Close(websocket.StatusNormalClosure, "") }

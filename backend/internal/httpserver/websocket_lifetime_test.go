package httpserver

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"webfile/internal/operations"
)

func TestElevationRevocationClosesUpgradedWorkerConnection(t *testing.T) {
	target, _ := testDownloadServer(t)
	defer target.files.Close()
	ops := operations.New(20)
	defer ops.Close(t.Context())
	lifetime, revoke := context.WithCancel(t.Context())
	defer revoke()
	worker := NewWorker(target.files, nil, nil, nil, ops, t.TempDir())
	server := httptest.NewServer(worker.HandlerForLifetime(lifetime))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/fs/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	var msg websocketServerMessage
	if err := wsjson.Read(ctx, conn, &msg); err != nil || msg.Type != "ready" {
		t.Fatalf("websocket did not become ready: %+v, %v", msg, err)
	}
	revoke()
	if err := wsjson.Read(ctx, conn, &msg); err == nil || ctx.Err() != nil {
		t.Fatalf("revocation did not close the websocket: %v", err)
	}
}

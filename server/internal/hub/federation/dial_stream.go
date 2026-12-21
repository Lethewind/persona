package federation

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/buswire"
)

// DialStream opens a multiplexed HTTP stream to the other hub. It was moved
// verbatim from the root peer_http.go so the link type owns its stream setup.
func (l *Link) DialStream(ctx context.Context) (net.Conn, error) {
	side := "a"
	if l.Dialer == l.H.HubID() {
		side = "d"
	}
	id := side + strconv.FormatInt(l.StreamN.Add(1), 10) + "_" + randomHex(4)
	if err := l.Mux.Open(id); err != nil {
		return nil, err
	}
	if _, err := buswire.Call(ctx, l.RPC, peerStreamMethod, peerStreamOpen{ID: id}); err != nil {
		l.Mux.Abort(id, err)
		return nil, err
	}
	mine, theirs := net.Pipe()
	l.Mux.Start(id, theirs)
	return mine, nil
}

// JoinNode copies bytes between a center's upgraded stream and a member's node pipe until either ends.
func JoinNode(conn net.Conn, buf *bufio.ReadWriter, pipe *NodePipe) {
	done := make(chan struct{}, 2)
	go func() {
		var src io.Reader = conn
		if buf != nil && buf.Reader.Buffered() > 0 {
			src = io.MultiReader(io.LimitReader(buf.Reader, int64(buf.Reader.Buffered())), conn)
		}
		_, _ = io.Copy(pipe.W, src)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, pipe.R)
		done <- struct{}{}
	}()
	<-done
	pipe.Close()
	conn.Close()
	<-done
}

// SpliceWS copies messages between a (outside) and b (manager) until either ends; the close code and reason go through.
func SpliceWS(a, b *websocket.Conn, movedReason string, why func() string, cut func() bool) {
	done := make(chan struct{}, 2)
	pass := func(from, to *websocket.Conn) {
		defer func() { done <- struct{}{} }()
		for {
			typ, data, err := from.Read(context.Background())
			if err != nil {
				code, reason := websocket.CloseStatus(err), ""
				var ce websocket.CloseError
				if errors.As(err, &ce) {
					reason = ce.Reason
				}
				switch code {
				case -1, websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure, websocket.StatusTLSHandshake:
					if cut != nil && cut() {
						code, reason = websocket.StatusTryAgainLater, movedReason
					} else {
						code, reason = websocket.StatusGoingAway, "the other side went away"
						if w := why(); w != "" && from == a {
							reason = w
						}
					}
				}
				_ = to.Close(code, reason)
				return
			}
			wctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			err = to.Write(wctx, typ, data)
			cancel()
			if err != nil {
				if cut != nil && cut() {
					_ = from.Close(websocket.StatusTryAgainLater, movedReason)
				} else {
					_ = from.Close(websocket.StatusGoingAway, "the other side went away")
				}
				return
			}
		}
	}
	go pass(a, b)
	go pass(b, a)
	<-done
	<-done
}

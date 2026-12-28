package server

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
)

// trackerConn is one signaling WebSocket. SDP payloads are JSON objects shaped
// like simple-peer's {type,sdp}; tracker ids are Latin-1 strings as in the
// WebTorrent tracker protocol.
type trackerConn struct {
	url      string
	conn     *websocket.Conn
	peerID   string
	infoHash string

	mu        sync.Mutex
	trackerID string
	interval  int
	closed    bool
}

type trackerMessage struct {
	Action    string          `json:"action"`
	Failure   string          `json:"failure reason,omitempty"`
	Warning   string          `json:"warning message,omitempty"`
	InfoHash  string          `json:"info_hash,omitempty"`
	PeerID    string          `json:"peer_id,omitempty"`
	OfferID   string          `json:"offer_id,omitempty"`
	Offer     *remoteSDP      `json:"offer,omitempty"`
	Interval  int             `json:"interval,omitempty"`
	TrackerID string          `json:"tracker id,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

type remoteSDP struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

type textAddr string

func (a textAddr) Network() string { return "tracker" }
func (a textAddr) String() string  { return string(a) }

func (s *Server) trackerLoop(url string) {
	backoff := 2 * time.Second
	for {
		select {
		case <-s.done:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		conn, _, err := websocket.Dial(ctx, url, nil)
		cancel()
		if err != nil {
			s.logf(LogWarn, "remote tracker %s: %v", url, err)
			if !sleepDone(s.done, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 2 * time.Second
		tr := &trackerConn{url: url, conn: conn, peerID: s.remote.peerID, infoHash: s.remote.infoHash, interval: 120}
		s.remote.add(tr)
		s.logf(LogInfo, "remote tracker %s connected", url)
		if err := tr.announce("started"); err != nil {
			s.logf(LogWarn, "remote tracker %s announce: %v", url, err)
		} else {
			go tr.keepalive(s.done)
			s.trackerRead(tr)
		}
		s.remote.remove(tr)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
}

func sleepDone(done <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return false
	case <-t.C:
		return true
	}
}

func (r *remoteState) add(tr *trackerConn) {
	r.mu.Lock()
	r.conns[tr.url] = tr
	r.mu.Unlock()
}

func (r *remoteState) remove(tr *trackerConn) {
	r.mu.Lock()
	if r.conns[tr.url] == tr {
		delete(r.conns, tr.url)
	}
	r.mu.Unlock()
}

func (r *remoteState) closeAll() {
	r.mu.Lock()
	list := make([]*trackerConn, 0, len(r.conns))
	for _, tr := range r.conns {
		list = append(list, tr)
	}
	r.mu.Unlock()
	for _, tr := range list {
		tr.close()
	}
}

func (s *Server) trackerRead(tr *trackerConn) {
	for {
		typ, data, err := tr.conn.Read(context.Background())
		if err != nil || typ != websocket.MessageText {
			return
		}
		var m trackerMessage
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.Action != "announce" {
			continue
		}
		if m.TrackerID != "" {
			tr.mu.Lock()
			tr.trackerID = m.TrackerID
			tr.mu.Unlock()
		}
		if m.Interval > 0 {
			tr.mu.Lock()
			tr.interval = m.Interval
			tr.mu.Unlock()
		}
		if m.Failure != "" {
			s.logf(LogWarn, "remote tracker %s: %s", tr.url, m.Failure)
			continue
		}
		if m.Warning != "" {
			s.logf(LogWarn, "remote tracker %s: %s", tr.url, m.Warning)
		}
		if m.InfoHash != "" && m.InfoHash != tr.infoHash {
			continue
		}
		if m.PeerID == tr.peerID {
			continue
		}
		if m.Offer != nil {
			s.onRemoteOffer(tr, m.PeerID, m.OfferID, m.Offer)
		}
	}
}

func validBinaryID(s string) bool {
	n := 0
	for _, r := range s {
		if r > 255 {
			return false
		}
		n++
	}
	return n == 20
}

func (s *Server) onRemoteOffer(tr *trackerConn, peerID, offerID string, offer *remoteSDP) {
	if !validBinaryID(peerID) || !validBinaryID(offerID) || offer == nil || offer.Type != "offer" || offer.SDP == "" || len(offer.SDP) > 256*1024 {
		return
	}
	key := tr.url + "\x00" + peerID + "\x00" + offerID
	s.mu.Lock()
	if s.stopped || s.byUfrag[key] != nil || s.pending >= MaxPending {
		s.mu.Unlock()
		return
	}
	p := newPeer(s, key, textAddr(peerID))
	p.srcIP = "tracker:" + tr.url
	s.pending++
	s.pendIP[p.srcIP]++
	s.byUfrag[key] = p
	s.mu.Unlock()
	s.logf(LogInfo, "remote offer from %s via %s", peerID, tr.url)
	go p.startRemote(offer.SDP, func(answerSDP string) error {
		return tr.answer(peerID, offerID, answerSDP)
	})
}

func (c *trackerConn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	return c.conn.Write(ctx, websocket.MessageText, b)
}

func (c *trackerConn) announce(event string) error {
	return c.send(map[string]any{
		"action":     "announce",
		"info_hash":  c.infoHash,
		"peer_id":    c.peerID,
		"uploaded":   0,
		"downloaded": 0,
		"left":       0,
		"event":      event,
	})
}

func (c *trackerConn) answer(toPeerID, offerID, sdp string) error {
	m := map[string]any{
		"action":     "announce",
		"info_hash":  c.infoHash,
		"peer_id":    c.peerID,
		"to_peer_id": toPeerID,
		"offer_id":   offerID,
		"answer":     map[string]string{"type": "answer", "sdp": sdp},
	}
	c.mu.Lock()
	if c.trackerID != "" {
		m["trackerid"] = c.trackerID
	}
	c.mu.Unlock()
	return c.send(m)
}

func (c *trackerConn) keepalive(done <-chan struct{}) {
	for {
		c.mu.Lock()
		interval := c.interval
		c.mu.Unlock()
		if interval < 30 {
			interval = 30
		}
		if !sleepDone(done, time.Duration(interval)*time.Second/2) {
			return
		}
		if err := c.announce("update"); err != nil {
			return
		}
	}
}

func (c *trackerConn) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
	}
	c.mu.Unlock()
}

// remoteICEServers returns a copy so callers cannot mutate the defaults.
func (r *remoteState) remoteICEServers() []webrtc.ICEServer {
	out := make([]webrtc.ICEServer, len(r.iceServer))
	copy(out, r.iceServer)
	return out
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

package server

import (
	"crypto/rand"
	"crypto/sha1"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// Remote mode uses public WebTorrent-compatible trackers only as a signaling
// rendezvous. The game traffic itself still travels over the WebRTC data
// channel; no account or server setup is required.
var DefaultRemoteTrackers = []string{
	"wss://tracker.openwebtorrent.com",
	"wss://tracker.webtorrent.dev",
}

var DefaultRemoteICEServers = []webrtc.ICEServer{
	{URLs: []string{"stun:stun.l.google.com:19302", "stun:stun.cloudflare.com:3478"}},
}

type remoteState struct {
	code      string
	infoHash  string
	peerID    string
	trackers  []string
	iceServer []webrtc.ICEServer

	mu    sync.Mutex
	conns map[string]*trackerConn
}

// StartRemote starts the signaled, full-ICE mode. It binds no local UDP port:
// each accepted offer gets its own Pion PeerConnection and gathers host and
// server-reflexive candidates.
func StartRemote(cfg Config) (*Server, error) {
	if cfg.LogLevel < LogDebug || cfg.LogLevel > LogOff {
		return nil, fmt.Errorf("%w: log level %d", ErrArg, cfg.LogLevel)
	}
	if cfg.CertPath == "" {
		return nil, fmt.Errorf("%w: certificate path is required", ErrArg)
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.PingInterval, 2*time.Second)
	def(&cfg.HelloTimeout, 10*time.Second)
	def(&cfg.StunTimeout, 15*time.Second)
	def(&cfg.CloseFlush, 2*time.Second)
	def(&cfg.StopFlush, 500*time.Millisecond)
	if cfg.QueueMaxBytes <= 0 {
		cfg.QueueMaxBytes = QueueMaxBytes
	}
	if cfg.MaxPendingPerIP <= 0 {
		cfg.MaxPendingPerIP = 4
	}
	if cfg.QueueMaxEvents <= 0 {
		cfg.QueueMaxEvents = QueueMaxEvents
	}
	trackers := cfg.RemoteTrackers
	if len(trackers) == 0 {
		trackers = DefaultRemoteTrackers
	}
	trackers = cleanTrackers(trackers)
	if len(trackers) == 0 {
		return nil, fmt.Errorf("%w: no remote tracker URL", ErrArg)
	}
	iceServers := cfg.RemoteICEServers
	if len(iceServers) == 0 {
		iceServers = DefaultRemoteICEServers
	}

	cert, status, err := LoadOrCreateCert(cfg.CertPath, time.Now())
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:      cfg,
		ip:       net.IPv4zero,
		cert:     cert,
		wcert:    webrtc.CertificateFromX509(cert.Key, cert.X509),
		queue:    newEventQueue(cfg.QueueMaxBytes, cfg.QueueMaxEvents),
		done:     make(chan struct{}),
		byUfrag:  map[string]*peer{},
		byAddr:   map[string]*peer{},
		sessions: map[int32]*peer{},
		pendIP:   map[string]int{},
	}
	s.logLevel.Store(int32(cfg.LogLevel))
	s.ufrag, s.pwd = RandomString(8), RandomString(24)
	code, err := RandomCode(12)
	if err != nil {
		return nil, fmt.Errorf("%w: remote code: %v", ErrInternal, err)
	}
	s.token = code // the room code is the bearer hello token in remote mode
	h := sha1.Sum([]byte("iwyknet/remote/" + code))
	peerID, err := RandomPeerID('H')
	if err != nil {
		return nil, fmt.Errorf("%w: remote peer id: %v", ErrInternal, err)
	}
	s.remote = &remoteState{
		code:      code,
		infoHash:  latin1String(h[:]),
		peerID:    peerID,
		trackers:  trackers,
		iceServer: iceServers,
		conns:     map[string]*trackerConn{},
	}
	switch status {
	case CertRegenerated:
		s.logf(LogWarn, "DTLS certificate was unreadable or expiring and has been regenerated (phones need a new QR scan)")
	case CertCreated:
		s.logf(LogInfo, "created DTLS certificate")
	}
	s.logf(LogInfo, "remote code %s; signaling on %d tracker(s)", code, len(trackers))
	for _, url := range trackers {
		go s.trackerLoop(url)
	}
	go s.keepalive()
	return s, nil
}

func cleanTrackers(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, u := range in {
		u = strings.TrimSpace(u)
		if u == "" || !(strings.HasPrefix(u, "ws://") || strings.HasPrefix(u, "wss://")) || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

// RandomCode makes a remote room code: uppercase, no confusable characters.
func RandomCode(n int) (string, error) {
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	r := make([]byte, n)
	if _, err := rand.Read(r); err != nil {
		return "", err
	}
	for i, v := range r {
		b[i] = alphabet[int(v)%len(alphabet)]
	}
	return string(b), nil
}

// RandomPeerID makes a 20-byte tracker peer id, rendered as a Latin-1 string.
// kind is 'H' for the host and 'P' for a phone.
func RandomPeerID(kind byte) (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	copy(b, []byte{'-', 'I', 'W', 'Y', 'K', '-', kind, '-'})
	return latin1String(b), nil
}

// latin1String maps bytes 1:1 to Unicode code points 0..255. The tracker
// protocol sends its 20-byte fields this way inside JSON text.
func latin1String(b []byte) string {
	r := make([]rune, len(b))
	for i, v := range b {
		r[i] = rune(v)
	}
	return string(r)
}

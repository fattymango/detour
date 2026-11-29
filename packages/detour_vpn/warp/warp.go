package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"

	connectip "github.com/Diniboy1123/connect-ip-go"
	"github.com/Diniboy1123/usque/api"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

const (
	sni        = "consumer-masque.cloudflareclient.com"
	connectURI = "https://cloudflareaccess.com"
	endpointH2 = "162.159.198.2"
	port       = 443

	h3Timeout = 6 * time.Second
	h2Timeout = 10 * time.Second
)

// account is one registered WARP device. It holds its private key.
type account struct {
	PrivateKey string `json:"privateKey"`
	PeerKey    string `json:"peerKey"`
	Endpoint   string `json:"endpoint"`
	IPv4       string `json:"ipv4"`
}

// register creates a WARP device. The user has accepted Cloudflare's terms.
func register() (*account, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	priv, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	device, err := api.Register("PC", "en_US", "", true)
	if err != nil {
		return nil, fmt.Errorf("couldn't register with Cloudflare: %w", err)
	}
	enrolled, err := api.EnrollKey(device.ID, device.Token, pub, "")
	if err != nil {
		return nil, fmt.Errorf("couldn't register with Cloudflare: %w", err)
	}
	if len(enrolled.Config.Peers) == 0 {
		return nil, errors.New("Cloudflare sent no server")
	}
	peer := enrolled.Config.Peers[0]
	host, _, err := net.SplitHostPort(peer.Endpoint.V4)
	if err != nil {
		return nil, fmt.Errorf("Cloudflare sent a bad server address: %w", err)
	}
	acc := &account{
		PrivateKey: base64.StdEncoding.EncodeToString(priv),
		PeerKey:    peer.PublicKey,
		Endpoint:   host,
		IPv4:       strings.TrimSuffix(enrolled.Config.Interface.Addresses.V4, "/32"),
	}
	if _, err := newDialer(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

type dialer struct {
	key  *ecdsa.PrivateKey
	peer *ecdsa.PublicKey
	h3   *net.UDPAddr
	h2   *net.TCPAddr
	via  string // "h3" or "h2", whichever worked last
	last time.Time
}

func newDialer(acc *account) (*dialer, error) {
	der, err := base64.StdEncoding.DecodeString(acc.PrivateKey)
	if err != nil {
		return nil, errors.New("bad private key")
	}
	key, err := x509.ParseECPrivateKey(der)
	if err != nil {
		return nil, errors.New("bad private key")
	}
	block, _ := pem.Decode([]byte(acc.PeerKey))
	if block == nil {
		return nil, errors.New("bad server key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errors.New("bad server key")
	}
	peer, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("bad server key")
	}
	ip, v4 := net.ParseIP(acc.Endpoint), net.ParseIP(acc.IPv4)
	if ip == nil || v4 == nil || v4.To4() == nil {
		return nil, errors.New("bad address")
	}
	return &dialer{
		key:  key,
		peer: peer,
		h3:   &net.UDPAddr{IP: ip, Port: port},
		h2:   &net.TCPAddr{IP: net.ParseIP(endpointH2), Port: port},
	}, nil
}

func selfSigned(key *ecdsa.PrivateKey) ([]byte, error) {
	now := time.Now()
	return x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(0),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	}, &x509.Certificate{}, &key.PublicKey, key)
}

// dial tries HTTP/3 first, then HTTP/2 for networks that block UDP. It starts
// with whatever worked last.
func (d *dialer) dial(ctx context.Context) (link, error) {
	order := []string{"h3", "h2"}
	if d.via == "h2" && time.Since(d.last) < 10*time.Minute {
		order = []string{"h2", "h3"}
	}
	var failed error
	for _, via := range order {
		l, err := d.dialVia(ctx, via)
		if err == nil {
			if d.via != via {
				d.last = time.Now()
			}
			d.via = via
			return l, nil
		}
		failed = err
		if strings.Contains(err.Error(), "login failed") {
			return nil, errors.New("login failed")
		}
	}
	return nil, fmt.Errorf("couldn't reach Cloudflare: %w", failed)
}

func (d *dialer) dialVia(ctx context.Context, via string) (link, error) {
	// A new certificate each time: they last a day, but the app may run longer.
	cert, err := selfSigned(d.key)
	if err != nil {
		return nil, err
	}
	cfg, err := api.PrepareTlsConfig(d.key, d.peer, [][]byte{cert}, sni, false)
	if err != nil {
		return nil, err
	}
	timeout, useH2 := h3Timeout, via == "h2"
	var addr net.Addr = d.h3
	if useH2 {
		timeout, addr = h2Timeout, d.h2
	}
	// The connection lives on ctx after dialing, so only a timeout cancels it.
	connCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(timeout, cancel)
	udp, tr, conn, rsp, err := api.ConnectTunnel(connCtx, cfg, &quic.Config{EnableDatagrams: true}, connectURI, addr, useH2)
	if err == nil && rsp.StatusCode != 200 {
		err = fmt.Errorf("server answered %s", rsp.Status)
	}
	if !timer.Stop() && err == nil {
		err = context.DeadlineExceeded
	}
	l := &warpLink{conn: conn, tr: tr, udp: udp, cancel: cancel}
	if err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

type warpLink struct {
	conn   *connectip.Conn
	tr     *http3.Transport
	udp    *net.UDPConn
	cancel context.CancelFunc
}

func (l *warpLink) Send(buf []byte, n int) ([]byte, error) {
	return l.conn.WritePacketBuffer(buf, headroom, n)
}

func (l *warpLink) Receive() ([]byte, error) {
	return l.conn.ReadPacketZeroCopy(true)
}

func (l *warpLink) Close() error {
	if l.conn != nil {
		l.conn.Close()
	}
	if l.tr != nil {
		l.tr.Close()
	}
	if l.udp != nil {
		l.udp.Close()
	}
	l.cancel()
	return nil
}

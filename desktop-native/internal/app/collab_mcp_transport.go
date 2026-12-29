package app

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// The caller supplies a canonical collabBase URL including the instance
// prefix. Transport state never includes a panel token, cookie jar or MCP session.
var panelClients panelClientPool

type panelClientPool struct {
	sync.Mutex
	tlsConfig func() *tls.Config
	clients   map[string]*http.Client
	network   panelNetwork
	trust     panelTrust
}

type panelTrust struct {
	path, override         string
	digest, overrideDigest [32]byte
	roots                  *x509.CertPool
}

func panelBundle(path string) []byte {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

// Same resolution order and additive trust as x3CustomTLS, but check the
// bundle contents under the client pool lock, including in-place rotations.
func (p *panelClientPool) customTLS() *tls.Config {
	x3CA.Lock()
	setting := x3CA.setting
	x3CA.Unlock()
	path := x3ResolveCAPath(setting, os.Getenv)
	override := os.Getenv("SSL_CERT_FILE")
	if path == "" && p.trust.roots == nil {
		return nil
	}
	pem := panelBundle(path)
	base := pem
	if override != path {
		base = panelBundle(override)
	}
	next := panelTrust{path: path, override: override, digest: sha256.Sum256(pem), overrideDigest: sha256.Sum256(base)}
	prev := p.trust
	prev.roots = nil
	if next != prev {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		// Go 1.27 caches SSL_CERT_FILE as the Windows system pool.
		// Platform roots have no enumerated subjects. If the process
		// loaded file-only roots, rebuild those from the current file
		// instead of appending a new bundle to a revoked trust anchor.
		if runtime.GOOS == "windows" && os.Getenv("SSL_CERT_DIR") == "" && len(roots.Subjects()) > 0 {
			roots = x509.NewCertPool()
			roots.AppendCertsFromPEM(base)
		}
		if path != "" && !roots.AppendCertsFromPEM(pem) {
			log.Print("[Network] failed to load custom CA bundle for panel MCP")
		}
		next.roots = roots
		p.trust = next
	}
	return &tls.Config{RootCAs: p.trust.roots}
}

type panelNetwork struct {
	proxy       [32]byte
	roots       *x509.CertPool // immutable for the lifetime of a bundle revision
	certificate [32]byte
}

func (p *panelClientPool) reset() {
	p.Lock()
	defer p.Unlock()
	p.closeLocked()
}

func (p *panelClientPool) closeLocked() {
	for _, c := range p.clients {
		c.CloseIdleConnections()
	}
	clear(p.clients)
	p.network = panelNetwork{}
}

func (p *panelClientPool) client(endpoint *url.URL) (*http.Client, error) {
	p.Lock()
	defer p.Unlock()
	// Same proxy selection as http.ProxyFromEnvironment, without its process-
	// lifetime environment cache. Freeze the selected route for this transport.
	env := httpproxy.FromEnvironment()
	network := panelNetwork{proxy: sha256.Sum256([]byte(env.HTTPProxy + "\x00" + env.HTTPSProxy + "\x00" + env.NoProxy))}
	loadTLS := p.tlsConfig
	if loadTLS == nil {
		loadTLS = p.customTLS
	}
	cfg := loadTLS()
	if cfg != nil {
		network.roots = cfg.RootCAs
		h := sha256.New()
		for _, chain := range cfg.Certificates {
			for _, der := range chain.Certificate {
				h.Write(der)
			}
		}
		copy(network.certificate[:], h.Sum(nil))
	}
	// A callback can select a different identity at each handshake.
	unpooled := os.Getenv("ALMA_COLLAB_POOL") == "0" || cfg != nil && cfg.GetClientCertificate != nil
	if network != p.network || unpooled {
		p.closeLocked()
		p.network = network
	}
	key := endpoint.String()
	if c := p.clients[key]; c != nil {
		return c, nil
	}
	proxy, err := env.ProxyFunc()(endpoint)
	if err != nil {
		return nil, errWorkAgent
	}
	tr := &http.Transport{
		Proxy:               http.ProxyURL(proxy),
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:     cfg,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 4,
		DisableKeepAlives:   unpooled,
	}
	// Match the dedicated HTTP/1 transport even if HTTP/2 is enabled by default.
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if !unpooled {
		if p.clients == nil {
			p.clients = make(map[string]*http.Client)
		}
		if len(p.clients) >= 16 {
			for k, old := range p.clients {
				old.CloseIdleConnections()
				delete(p.clients, k)
				break
			}
		}
		p.clients[key] = c
	}
	return c, nil
}

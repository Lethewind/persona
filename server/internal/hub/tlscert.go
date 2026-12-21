package hub

import (
	"crypto/tls"
	"time"

	"github.com/nwverse/persona/server/internal/link"
)

func loadTLSFiles(certFile, keyFile string) (tls.Certificate, string, error) {
	return link.LoadTLSFiles(certFile, keyFile)
}

func loadOrCreateTLS(dir string, names []string, now time.Time) (tls.Certificate, string, error) {
	return link.LoadOrCreateHubTLS(dir, names, now)
}

// Public certificates reveal only the synthetic hub name. Clients pin the SPKI.
func (h *Hub) tlsNames() []string { return []string{h.hubID() + ".persona.invalid"} }

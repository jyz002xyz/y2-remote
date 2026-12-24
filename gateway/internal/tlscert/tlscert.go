// Package tlscert reads the certificate and private key used when the gateway listens on TLS directly,
// detects file updates and reloads them without a restart (docs/ARCHITECTURE.md).
//
// Obtaining and renewing the certificate is done by a separate mechanism (lego, certbot, tailscale cert, etc.;
// see docs/CONFIGURATION.md); the gateway only reads it.
// Updates replace files by rename within the same directory, key first and then certificate.
// So during an update the key and certificate may temporarily not match. When reloading fails
// (unreadable, unparsable, mismatched pair, expired), the gateway keeps using the old pair and logs a warning.
package tlscert

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Default locations (the convention shared with the mechanism that issues certificates)
const (
	DefaultDir  = "/etc/y2-remote/tls"
	DefaultCert = DefaultDir + "/fullchain.pem"
	DefaultKey  = DefaultDir + "/privkey.pem"
	// Group is the group that can read the private key. The user running the gateway belongs to this group
	Group = "y2-remote-tls"
)

// CheckInterval is the minimum interval for checking file updates during TLS handshakes.
const CheckInterval = time.Second

// Load reads the certificate and private key and checks that they match and are within their validity period.
// It returns an error that explains the cause of a failure (permissions, missing file, mismatched pair, expired).
func Load(certPath, keyPath string, now time.Time) (*tls.Certificate, error) {
	certPEM, err := readFile("certificate", certPath)
	if err != nil {
		return nil, err
	}
	keyPEM, err := readFile("private key", keyPath)
	if err != nil {
		return nil, err
	}
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("cannot use certificate %s and private key %s as a pair (they do not match, e.g. in the middle of an update, or the format is invalid): %w", certPath, keyPath, err)
	}
	if c.Leaf == nil {
		if c.Leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return nil, fmt.Errorf("cannot parse certificate %s: %w", certPath, err)
		}
	}
	if now.After(c.Leaf.NotAfter) {
		return nil, fmt.Errorf("certificate %s has expired (%s); check the automatic certificate renewal", certPath, c.Leaf.NotAfter.Local().Format(time.DateTime))
	}
	if now.Before(c.Leaf.NotBefore) {
		return nil, fmt.Errorf("certificate %s is not valid yet (valid from %s)", certPath, c.Leaf.NotBefore.Local().Format(time.DateTime))
	}
	return &c, nil
}

// maxFile is far above the size of any certificate chain or key.
const maxFile = 1 << 20

// readRegular reads path, which may be a symbolic link (as certificate tools make them) but must lead to a regular
// file: opening a pipe or a device could wait forever.
func readRegular(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(b) > maxFile {
		return nil, errors.New("the file is too large")
	}
	return b, err
}

func readFile(what, path string) ([]byte, error) {
	b, err := readRegular(path)
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, fs.ErrPermission):
		return nil, fmt.Errorf("no permission to read %s %s; check that the user running the gateway belongs to the %s group (and logged in again after being added), and check the directory and file permissions: %w", what, path, Group, err)
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s %s does not exist; check that the certificate has been issued and that the paths (-tls-cert / -tls-key) are correct: %w", what, path, err)
	default:
		return nil, fmt.Errorf("cannot read %s %s: %w", what, path, err)
	}
}

// stamp records file identity (including the inode, to detect replacement by rename), modification time and size.
type stamp struct {
	cert, key os.FileInfo
}

func statPair(certPath, keyPath string) (stamp, error) {
	c, err := os.Stat(certPath)
	if err != nil {
		return stamp{}, err
	}
	k, err := os.Stat(keyPath)
	if err != nil {
		return stamp{}, err
	}
	// On Windows, a FileInfo from os.Stat reads the file's identity from its path only when it is first compared. By
	// then the file may have been replaced, and the old stamp would take on the identity of the new file. Comparing each
	// with itself reads it now
	os.SameFile(c, c)
	os.SameFile(k, k)
	return stamp{c, k}, nil
}

func sameFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func (s stamp) equal(o stamp) bool { return sameFile(s.cert, o.cert) && sameFile(s.key, o.key) }

// Reloader holds the current certificate and reloads it when it has been updated. Pass it to tls.Config.GetCertificate.
type Reloader struct {
	certPath, keyPath string
	log               *slog.Logger
	interval          time.Duration
	now               func() time.Time

	mu        sync.Mutex
	cur       *tls.Certificate
	curStamp  stamp
	lastCheck time.Time
	warned    string // the last warning issued (do not repeat warnings with the same cause)
}

// New reads the certificate at startup. If it cannot be read, it returns an error explaining the cause
// (the caller refuses to start).
func New(certPath, keyPath string, log *slog.Logger) (*Reloader, error) {
	r := &Reloader{certPath: certPath, keyPath: keyPath, log: log, interval: CheckInterval, now: time.Now}
	st, err := statPair(certPath, keyPath)
	if err != nil {
		// Explain a stat failure with the same wording as Load
		if _, lerr := Load(certPath, keyPath, r.now()); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	c, err := Load(certPath, keyPath, r.now())
	if err != nil {
		return nil, err
	}
	r.cur, r.curStamp, r.lastCheck = c, st, r.now()
	if st.key.Mode().Perm()&0o004 != 0 {
		log.Warn("private key is world-readable (the convention is 0640, group "+Group+")", "path", keyPath, "mode", st.key.Mode().Perm().String())
	}
	return r, nil
}

// Current returns the certificate currently in use.
func (r *Reloader) Current() *tls.Certificate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

// GetCertificate is for tls.Config.GetCertificate. It reloads if needed and returns the current certificate.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.Check()
	return r.Current(), nil
}

// Check checks the files for updates and reloads them if at least interval has passed since the last check.
// On failure it keeps using the old pair and warns only once for the same cause.
func (r *Reloader) Check() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if now.Sub(r.lastCheck) < r.interval {
		return
	}
	r.lastCheck = now
	st, err := statPair(r.certPath, r.keyPath)
	if err != nil {
		r.warnOnce("cannot check the certificate files; keeping the old certificate", err)
		return
	}
	if st.equal(r.curStamp) {
		r.warned = ""
		return
	}
	c, err := Load(r.certPath, r.keyPath, now)
	if err != nil {
		r.warnOnce("cannot use the updated certificate; keeping the old certificate (if an update is in progress, it is reloaded at the next check)", err)
		return
	}
	r.cur, r.curStamp, r.warned = c, st, ""
	r.log.Info("certificate reloaded", Describe(c)...)
}

func (r *Reloader) warnOnce(msg string, err error) {
	key := msg + err.Error()
	if r.warned == key {
		return
	}
	r.warned = key
	r.log.Warn(msg, "err", err, "cert", r.certPath, "key", r.keyPath)
}

// Describe returns the certificate's names and expiry for logging.
func Describe(c *tls.Certificate) []any {
	if c == nil || c.Leaf == nil {
		return nil
	}
	return []any{"names", strings.Join(c.Leaf.DNSNames, ","), "not_after", c.Leaf.NotAfter.Local().Format(time.DateTime)}
}

// Uncovered returns the names the certificate does not cover (*.rd.example.net covers host1.rd.example.net).
func Uncovered(c *tls.Certificate, hosts []string) []string {
	var out []string
	for _, h := range hosts {
		if c == nil || c.Leaf == nil || c.Leaf.VerifyHostname(h) != nil {
			out = append(out, h)
		}
	}
	return out
}

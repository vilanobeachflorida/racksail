package mail

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// The module's own secrets, kept under its core.module resource: made the
// first time it starts, and read by plans when they write what the mail
// service and webmail need.
const (
	// secretDKIM is the seed every domain's DKIM keys are derived from,
	// so planning a domain twice, or previewing it, gives the same key.
	secretDKIM        = "dkim-seed"
	secretAdmin       = "admin-password"
	secretPlatform    = "platform-password"
	secretSRS         = "srs-secret"
	secretToken       = "token-key"
	secretFingerprint = "fingerprint-key"
	secretDESKey      = "webmail-des-key"
	// secretValkey is what Rspamd signs in to its Valkey with.
	secretValkey = "valkey-password"
	// secretSieve and secretJMAP are what Cyrus signs in to Postfix with
	// to send its mailboxes' mail.
	secretSieve = "sieve-password"
	secretJMAP  = "jmap-password"
)

var moduleSecrets = []string{secretDKIM, secretAdmin, secretPlatform, secretSRS, secretToken, secretFingerprint, secretDESKey, secretValkey,
	secretSieve, secretJMAP}

// randomSecret makes a secret of n random bytes, written in hex, or for
// webmail's DES key the 24 characters Roundcube wants.
func randomSecret(name string) ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if name == secretDESKey {
		return []byte(base64.RawURLEncoding.EncodeToString(b)[:24]), nil
	}
	return []byte(hex.EncodeToString(b)), nil
}

// moduleID is the mail module's core.module resource, which owns its
// secrets.
func (m *Module) moduleID() (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return "", ErrNoSeed.New()
	}
	id, ok := svc.Modules.Resource(m.Manifest().ID)
	if !ok {
		return "", ErrNoSeed.New()
	}
	return id, nil
}

// secretRef names one of the module's secrets.
func (m *Module) secretRef(name string) (secrets.Ref, error) {
	id, err := m.moduleID()
	if err != nil {
		return "", err
	}
	return secrets.NewRef(id, name), nil
}

// ensureSecrets makes the module's secrets that don't exist yet.
func (m *Module) ensureSecrets(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return errors.New("mail: the module started without its services")
	}
	for _, name := range moduleSecrets {
		ref, err := m.secretRef(name)
		if err != nil {
			return err
		}
		if _, err := svc.Secrets.Get(ctx, ref); err == nil {
			continue
		} else if !secrets.ErrNotFound.Is(err) {
			return err
		}
		v, err := randomSecret(name)
		if err != nil {
			return err
		}
		if err := svc.Secrets.Put(ctx, ref, v); err != nil {
			return err
		}
	}
	return nil
}

// secret reads one of the module's secrets with r, which is a plan's
// reader or the panel's store.
func (m *Module) secret(ctx context.Context, r secrets.Reader, name string) (string, error) {
	ref, err := m.secretRef(name)
	if err != nil {
		return "", err
	}
	if r == nil {
		if svc := m.services(); svc != nil && svc.Secrets != nil {
			r = svc.Secrets
		}
	}
	if r == nil {
		return "", ErrNoSeed.New()
	}
	v, err := r.Get(ctx, ref)
	if secrets.ErrNotFound.Is(err) {
		return "", ErrNoSeed.New()
	}
	return string(v), err
}

// derivedSalt makes the salt of a password's hash from what identifies
// the password, so the same password version always hashes the same.
func derivedSalt(key, purpose, ref string) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(purpose + "\x00" + ref))
	return mac.Sum(nil)[:16]
}

// DKIMKey is a domain's key for one selector.
type dkimKey struct {
	Selector  string
	Algorithm string
	// Private is the key in PEM, as Rspamd reads it.
	Private []byte
	// Record is the TXT record that publishes it.
	Record string
}

// keyCache keeps derived keys, since making an RSA key takes a moment.
type keyCache struct {
	mu   sync.Mutex
	keys map[string]dkimKey
}

func newKeyCache() *keyCache { return &keyCache{keys: map[string]dkimKey{}} }

// dkimKeyFor derives a domain's key for a selector from the module's seed:
// the same domain, selector and algorithm always give the same key, and
// nobody without the seed can work it out.
func (m *Module) dkimKeyFor(ctx context.Context, r secrets.Reader, domain store.ID, selector, algorithm string, bits int) (dkimKey, error) {
	seed, err := m.secret(ctx, r, secretDKIM)
	if err != nil {
		return dkimKey{}, err
	}
	if algorithm == "" {
		algorithm = "rsa"
	}
	if algorithm == "rsa" && bits == 0 {
		bits = defaultDKIMBits
	}
	id := string(domain) + "\x00" + selector + "\x00" + algorithm + "\x00" + strconv.Itoa(bits)
	mac := hmac.New(sha256.New, []byte(seed))
	mac.Write([]byte("racksail dkim\x00" + id))
	material := mac.Sum(nil)
	cacheKey := hex.EncodeToString(material)
	m.keys.mu.Lock()
	if k, ok := m.keys.keys[cacheKey]; ok {
		m.keys.mu.Unlock()
		return k, nil
	}
	m.keys.mu.Unlock()
	k, err := deriveDKIM(material, selector, algorithm, bits)
	if err != nil {
		return dkimKey{}, err
	}
	m.keys.mu.Lock()
	if len(m.keys.keys) > 10_000 {
		clear(m.keys.keys)
	}
	m.keys.keys[cacheKey] = k
	m.keys.mu.Unlock()
	return k, nil
}

// deriveDKIM makes a key from 32 bytes of key material.
func deriveDKIM(material []byte, selector, algorithm string, bits int) (dkimKey, error) {
	switch algorithm {
	case "ed25519":
		priv := ed25519.NewKeyFromSeed(material)
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return dkimKey{}, err
		}
		pub := priv.Public().(ed25519.PublicKey)
		return dkimKey{
			Selector: selector, Algorithm: algorithm,
			Private: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
			Record:  "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(pub),
		}, nil
	case "rsa":
		priv, err := deterministicRSA(newStream(material), bits)
		if err != nil {
			return dkimKey{}, err
		}
		pub, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			return dkimKey{}, err
		}
		return dkimKey{
			Selector: selector, Algorithm: algorithm,
			Private: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)}),
			Record:  "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(pub),
		}, nil
	}
	return dkimKey{}, fmt.Errorf("DKIM algorithm %q", algorithm)
}

// stream is a deterministic byte stream: SHA-256 of the key material and a
// counter, block after block.
type stream struct {
	key     []byte
	counter uint64
	buf     []byte
}

func newStream(key []byte) *stream { return &stream{key: key} }

func (s *stream) Read(p []byte) (int, error) {
	for len(s.buf) < len(p) {
		mac := hmac.New(sha256.New, s.key)
		var c [8]byte
		binary.BigEndian.PutUint64(c[:], s.counter)
		s.counter++
		mac.Write(c[:])
		s.buf = append(s.buf, mac.Sum(nil)...)
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// smallPrimes speed the search for primes up: candidates they divide are
// passed over without a Miller-Rabin test.
var smallPrimes = func() []int64 {
	var out []int64
	for n := int64(3); len(out) < 400; n += 2 {
		prime := true
		for _, p := range out {
			if p*p > n {
				break
			}
			if n%p == 0 {
				prime = false
				break
			}
		}
		if prime {
			out = append(out, n)
		}
	}
	return out
}()

// deterministicPrime finds a prime of bits bits, with its two top bits set
// so the product of two of them has twice as many, from the stream.
func deterministicPrime(r *stream, bits int) (*big.Int, error) {
	buf := make([]byte, bits/8)
	p := new(big.Int)
	mod := new(big.Int)
	for tries := 0; tries < 100_000; tries++ {
		if _, err := r.Read(buf); err != nil {
			return nil, err
		}
		buf[0] |= 0xC0
		buf[len(buf)-1] |= 1
		p.SetBytes(buf)
		composite := false
		for _, sp := range smallPrimes {
			if mod.Mod(p, big.NewInt(sp)).Sign() == 0 {
				composite = true
				break
			}
		}
		if !composite && p.ProbablyPrime(20) {
			return p, nil
		}
	}
	return nil, errors.New("no prime found for the DKIM key")
}

// deterministicRSA makes an RSA key of bits bits from the stream.
func deterministicRSA(r *stream, bits int) (*rsa.PrivateKey, error) {
	if bits < 1024 || bits%16 != 0 {
		return nil, fmt.Errorf("RSA keys of %d bits", bits)
	}
	e := big.NewInt(65537)
	one := big.NewInt(1)
	for tries := 0; tries < 100; tries++ {
		p, err := deterministicPrime(r, bits/2)
		if err != nil {
			return nil, err
		}
		q, err := deterministicPrime(r, bits/2)
		if err != nil {
			return nil, err
		}
		if p.Cmp(q) == 0 {
			continue
		}
		pm, qm := new(big.Int).Sub(p, one), new(big.Int).Sub(q, one)
		phi := new(big.Int).Mul(pm, qm)
		d := new(big.Int).ModInverse(e, phi)
		if d == nil {
			continue
		}
		n := new(big.Int).Mul(p, q)
		if n.BitLen() != bits {
			continue
		}
		key := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: n, E: 65537}, D: d, Primes: []*big.Int{p, q}}
		key.Precompute()
		if err := key.Validate(); err != nil {
			continue
		}
		return key, nil
	}
	return nil, errors.New("no RSA key found for the DKIM key")
}

// hashPassword hashes a mailbox's or app password's password for the
// mail service, with a salt derived from the reference to it.
func (m *Module) hashPassword(ctx context.Context, r secrets.Reader, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	value, err := r.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", err
	}
	key, err := m.secret(ctx, r, secretFingerprint)
	if err != nil {
		return "", err
	}
	return mailauth.HashPassword(string(value), derivedSalt(key, "password", ref)), nil
}

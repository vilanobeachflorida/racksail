package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An uploaded certificate travels in archives as a certificate item:
// its chain is the item's pem data and its key the item's secret key,
// as certificates read from other panels come.

// certificateItemKey is an uploaded certificate's key in archives.
func certificateItemKey(name string) string { return "certificate:" + name }

// exportCertificate is what an archive keeps of an uploaded certificate.
func (a accountArchive) exportCertificate(ctx context.Context, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	c, err := Certificate.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	chain, err := parseChain(c.Spec.Chain)
	if err != nil {
		return capabilities.ArchiveExport{}, fmt.Errorf("the certificate %s: %w", c.Spec.Name, err)
	}
	key := certificateItemKey(c.Spec.Name)
	item := capabilities.ArchiveItem{
		Type: capabilities.ItemCertificate, Key: key, Title: c.Spec.Name, Resource: c.ID,
		Certificate: &capabilities.CertificateItem{Hosts: certificateNames(chain[0]), NotAfter: chain[0].NotAfter},
		Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}},
	}
	rel := "data/web/certificates/" + string(c.ID) + ".pem"
	file := path.Join(dir, rel)
	exp := capabilities.ArchiveExport{
		Items: []capabilities.ArchiveItem{item},
		Contents: []capabilities.ArchiveContent{{
			Type: capabilities.ContentCertificate, Resource: c.ID, Item: key, Name: "pem", Path: rel, Format: capabilities.FormatPEM,
		}},
		Steps: []agent.Step{
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Dir(file), Mode: 0o750, Parents: true}),
			agent.WriteFile.Titled("Write the certificate "+c.Spec.Name, agent.WriteFileInput{Path: file, Content: []byte(c.Spec.Chain), Mode: 0o640}),
		},
	}
	if svc := a.m.svc(); c.Spec.Key != "" && svc != nil && svc.Secrets != nil {
		v, err := svc.Secrets.Get(ctx, secrets.Ref(c.Spec.Key))
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		exp.Secrets = append(exp.Secrets, capabilities.ArchiveSecret{Item: key, Name: "key", Value: string(v)})
	}
	return exp, nil
}

// importCertificate turns a certificate item into an uploaded
// certificate, its chain from the resource an archive Racksail made kept,
// the item's chain secret or the pem data a migration copied here, and its
// key from the item's secrets. The error says why it doesn't come over.
func (a accountArchive) importCertificate(ctx context.Context, it capabilities.ArchiveItem, req capabilities.ArchiveImport, taken map[string]bool) (changeset.Change, error) {
	key, ok := req.Secret(it.Key, "key")
	if !ok || strings.TrimSpace(key) == "" {
		return changeset.Change{}, errors.New("its private key didn't come with it; the edge obtains a certificate for its names instead")
	}
	name, chain := it.Title, ""
	var labels map[string]string
	if res, ok := req.Resources[it.Resource]; ok && it.Resource != "" && res.Kind == Certificate.Name() {
		var kept CertificateSpec
		if err := json.Unmarshal(res.Spec, &kept); err != nil {
			return changeset.Change{}, fmt.Errorf("its settings can't be read: %w", err)
		}
		name, chain = kept.Name, kept.Chain
		labels = store.UnreservedLabels(res.Labels)
	}
	if chain == "" {
		// A source that keeps the certificate in one file with its key
		// sends the chain with the key rather than copying the file.
		if sent, ok := req.Secret(it.Key, "chain"); ok && strings.TrimSpace(sent) != "" {
			chain = sent
		} else if d, ok := req.DataOf(it.Key, "pem"); ok && !d.Unpacked {
			read, err := a.readChain(ctx, d.Path)
			if err != nil {
				return changeset.Change{}, err
			}
			chain = read
		} else {
			return changeset.Change{}, errors.New("its chain didn't come with it; the edge obtains a certificate for its names instead")
		}
	}
	certs, err := parseChain(chain)
	if err != nil {
		return changeset.Change{}, fmt.Errorf("its chain can't be used: %w", err)
	}
	leaf := certs[0]
	if !time.Now().Before(leaf.NotAfter) {
		return changeset.Change{}, fmt.Errorf("it expired on %s; the edge obtains a certificate for its names instead", leaf.NotAfter.UTC().Format(time.DateOnly))
	}
	if err := checkKeyPair(chain, []byte(key)); err != nil {
		return changeset.Change{}, errors.New("the private key that came with it isn't its own")
	}
	// A certificate is for the names it names: under a domain the import
	// renames, it would serve none of the new names.
	for _, n := range certificateNames(leaf) {
		base := strings.TrimPrefix(n, "*.")
		if to := req.Domain(base); to != base {
			return changeset.Change{}, fmt.Errorf("it is for %s, which comes over as %s; the edge obtains a certificate for the new name instead", base, to)
		}
	}
	spec := CertificateSpec{Name: certificateName(name, leaf.Subject.CommonName, taken), Chain: chain}
	return changeset.Change{
		Op: changeset.OpCreate, Kind: Certificate.Name(), ID: store.NewID(Certificate.Info().Prefix), Scope: req.Scope,
		Spec: mustJSON(spec), Labels: labels, Secrets: map[string]string{"key": key},
	}, nil
}

// readChain reads a chain a migration copied to the server.
func (a accountArchive) readChain(ctx context.Context, p string) (string, error) {
	svc := a.m.svc()
	if svc == nil || svc.Agent == nil {
		return "", errors.New("its chain can't be read here")
	}
	f, err := agent.ReadFile.Call(ctx, svc.Agent, agent.ReadFileInput{Path: p, MaxBytes: maxChainBytes}, agent.CallOptions{})
	if err != nil {
		return "", fmt.Errorf("its chain couldn't be read: %w", err)
	}
	return string(f.Content), nil
}

// certificateName is the name an imported certificate takes: its own,
// made one the account doesn't have yet.
func certificateName(name, commonName string, taken map[string]bool) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if name == "" {
		name = commonName
	}
	if name == "" {
		name = "certificate"
	}
	if r := []rune(name); len(r) > 56 {
		name = strings.TrimSpace(string(r[:56]))
	}
	out := name
	for i := 2; taken[strings.ToLower(out)]; i++ {
		out = fmt.Sprintf("%s (%d)", name, i)
	}
	taken[strings.ToLower(out)] = true
	return out
}

// certificateNamesTaken are the names of an account's certificates, in
// lowercase, as the index tells them apart.
func certificateNamesTaken(ctx context.Context, rd store.Reader, scope store.Scope) (map[string]bool, error) {
	taken := map[string]bool{}
	q := store.Query{Kind: Certificate.Name(), Scope: &scope, Limit: store.MaxLimit}
	for {
		page, next, err := Certificate.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			taken[strings.ToLower(c.Spec.Name)] = true
		}
		if next == "" {
			return taken, nil
		}
		q.Cursor = next
	}
}

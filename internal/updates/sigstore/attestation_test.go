package sigstore_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore/sigstoretest"
)

var builder = sigstore.Identity{Subject: "https://github.com/example/tool/.github/workflows/release.yml@refs/heads/main", Issuer: sigstoretest.Issuer}

func TestVerifyAttestation(t *testing.T) {
	s, root := setup(t)
	for name, opts := range map[string]sigstoretest.Options{"Rekor v1": {}, "Rekor v2": {RekorV2: true}} {
		bundle := s.Attest(sigstoretest.Provenance("tool.tar.gz", release), builder.Subject, builder.Issuer, opts)
		res, err := sigstore.VerifyAttestation(root, bundle, sigstore.Provenance, "tool.tar.gz", digest(release), builder)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if res.SignedAt.IsZero() || res.Certificate == nil {
			t.Errorf("%s: result = %+v", name, res)
		}
	}
}

// People sign with their email address, such as Python's release managers.
func TestVerifyAPersonsSignature(t *testing.T) {
	s, root := setup(t)
	id := sigstore.Identity{Subject: "manager@example.org", Issuer: "https://accounts.example.com"}
	bundle := s.Sign(release, id.Subject, id.Issuer, sigstoretest.Options{})
	if _, err := sigstore.Verify(root, bundle, digest(release), id); err != nil {
		t.Error(err)
	}
	other := sigstore.Identity{Subject: "someone@example.org", Issuer: id.Issuer}
	if _, err := sigstore.Verify(root, bundle, digest(release), other); err == nil || !strings.Contains(err.Error(), "not someone@example.org") {
		t.Errorf("a signature by someone else: %v", err)
	}
}

func TestAttestationRefusals(t *testing.T) {
	s, root := setup(t)
	other, _ := setup(t)
	statement := sigstoretest.Provenance("tool.tar.gz", release)
	attest := func(statement []byte) []byte {
		return s.Attest(statement, builder.Subject, builder.Issuer, sigstoretest.Options{})
	}
	good := attest(statement)
	edit := func(b []byte, f func(envelope, entry map[string]any)) []byte {
		var m map[string]any
		json.Unmarshal(b, &m)
		envelope, _ := m["dsseEnvelope"].(map[string]any)
		f(envelope, m["verificationMaterial"].(map[string]any)["tlogEntries"].([]any)[0].(map[string]any))
		out, _ := json.Marshal(m)
		return out
	}
	// logged is the good bundle with the log entry of another one.
	logged := func(from []byte) []byte {
		var entry map[string]any
		edit(from, func(_, e map[string]any) { entry = e })
		return edit(good, func(_, e map[string]any) {
			for k, v := range entry {
				e[k] = v
			}
		})
	}
	elsewhere := sigstoretest.Provenance("tool.tar.gz", []byte("another build"))
	for name, tc := range map[string]struct {
		bundle []byte
		file   []byte
		called string
		id     sigstore.Identity
		want   string
	}{
		"another file":     {good, []byte("something else"), "tool.tar.gz", builder, "other files"},
		"another name":     {good, release, "tool-arm64.tar.gz", builder, "other files"},
		"another workflow": {good, release, "tool.tar.gz", sigstore.Identity{Subject: "https://github.com/example/fork/.github/workflows/release.yml@refs/heads/main", Issuer: builder.Issuer}, "not https://github.com/example/fork"},
		"another issuer":   {good, release, "tool.tar.gz", sigstore.Identity{Subject: builder.Subject, Issuer: "https://accounts.example.com"}, "vouched for by"},
		"another sigstore": {other.Attest(statement, builder.Subject, builder.Issuer, sigstoretest.Options{}), release, "tool.tar.gz", builder, "trusted root"},
		"another predicate": {attest([]byte(strings.Replace(string(statement), sigstore.Provenance, "https://in-toto.io/attestation/release/v0.2", 1))),
			release, "tool.tar.gz", builder, "not " + sigstore.Provenance},
		"another statement": {edit(good, func(e, _ map[string]any) {
			e["payload"] = base64.StdEncoding.EncodeToString(elsewhere)
		}), []byte("another build"), "tool.tar.gz", builder, "doesn't match"},
		"another payload type": {edit(good, func(e, _ map[string]any) { e["payloadType"] = "text/plain" }), release, "tool.tar.gz", builder, "not a statement"},
		"two signatures": {edit(good, func(e, _ map[string]any) {
			e["signatures"] = append(e["signatures"].([]any), e["signatures"].([]any)[0])
		}), release, "tool.tar.gz", builder, "2 signatures"},
		"the log entry of another statement": {logged(attest(elsewhere)), release, "tool.tar.gz", builder, "another statement"},
		"the log entry of another signature": {logged(attest(statement)), release, "tool.tar.gz", builder, "another signature"},
		"the log entry of a file":            {logged(s.Sign(release, builder.Subject, builder.Issuer, sigstoretest.Options{})), release, "tool.tar.gz", builder, "hashedrekord"},
		"a file's signature":                 {s.Sign(release, builder.Subject, builder.Issuer, sigstoretest.Options{}), release, "tool.tar.gz", builder, "no attestation"},
	} {
		_, err := sigstore.VerifyAttestation(root, tc.bundle, sigstore.Provenance, tc.called, digest(tc.file), tc.id)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want it to mention %q", name, err, tc.want)
		}
	}
	// An attestation is no signature of the file itself.
	if _, err := sigstore.Verify(root, good, digest(release), builder); err == nil || !strings.Contains(err.Error(), "attestation") {
		t.Errorf("an attestation as a file's signature: %v", err)
	}
}

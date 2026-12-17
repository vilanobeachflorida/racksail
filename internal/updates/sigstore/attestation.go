package sigstore

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// Provenance is the predicate type of SLSA provenance, which says what
// built a file and from what. GitHub's attestations of a workflow's builds
// are of this type.
const Provenance = "https://slsa.dev/provenance/v1"

// statementType is the payload type of statements about files, in-toto's.
const statementType = "application/vnd.in-toto+json"

// VerifyAttestation checks that a bundle holds an attestation of one file,
// signed as identity, against the trusted root: a statement of the given
// predicate type, such as Provenance, whose subjects include a file called
// name with the SHA-256 digest.
func VerifyAttestation(root *TrustedRoot, bundle []byte, predicateType, name string, digest []byte, id Identity) (*Result, error) {
	if len(digest) != sha256.Size {
		return nil, errors.New("the file's digest isn't a SHA-256")
	}
	raw, err := readBundle(bundle)
	if err != nil {
		return nil, err
	}
	if len(raw.DSSEEnvelope) == 0 {
		return nil, errors.New("the bundle holds no attestation")
	}
	var envelope struct {
		Payload     string `json:"payload"`
		PayloadType string `json:"payloadType"`
		Signatures  []struct {
			Sig string `json:"sig"`
		} `json:"signatures"`
	}
	if err := json.Unmarshal(raw.DSSEEnvelope, &envelope); err != nil {
		return nil, fmt.Errorf("reading the attestation: %w", err)
	}
	if envelope.PayloadType != statementType {
		return nil, fmt.Errorf("the attestation holds %q, not a statement about files", envelope.PayloadType)
	}
	if len(envelope.Signatures) != 1 {
		return nil, fmt.Errorf("the attestation has %d signatures, not one", len(envelope.Signatures))
	}
	payload, err := b64("the attestation's statement", envelope.Payload)
	if err != nil {
		return nil, err
	}
	b := &Bundle{MediaType: raw.MediaType}
	if b.Signature, err = b64("the signature", envelope.Signatures[0].Sig); err != nil {
		return nil, err
	}
	if err := b.readMaterial(raw); err != nil {
		return nil, err
	}
	if err := checkStatement(payload, predicateType, name, digest); err != nil {
		return nil, err
	}
	// What is signed is the statement with its type, each after its length.
	signed := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(statementType), statementType, len(payload), payload))
	stated := sha256.Sum256(payload)
	return b.verify(root, signed[:], id, func(e Entry) error { return checkAttestationBody(e, stated[:], b.Signature, b.Certificate) })
}

// checkStatement makes sure a statement is of the predicate type and about
// the file.
func checkStatement(payload []byte, predicateType, name string, digest []byte) error {
	var statement struct {
		Type    string `json:"_type"`
		Subject []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
		PredicateType string `json:"predicateType"`
	}
	if err := json.Unmarshal(payload, &statement); err != nil {
		return fmt.Errorf("reading the attestation's statement: %w", err)
	}
	if statement.Type != "https://in-toto.io/Statement/v1" {
		return fmt.Errorf("the attestation's statement is a %q, which isn't supported", statement.Type)
	}
	if statement.PredicateType != predicateType {
		return fmt.Errorf("the attestation says %s of the file, not %s", statement.PredicateType, predicateType)
	}
	for _, s := range statement.Subject {
		if s.Name == name && s.Digest["sha256"] == hex.EncodeToString(digest) {
			return nil
		}
	}
	return fmt.Errorf("the attestation is about other files than this %s", name)
}

// checkAttestationBody makes sure a log entry records this signature of
// this statement by this certificate, and not something else.
func checkAttestationBody(e Entry, statement, sig []byte, cert *x509.Certificate) error {
	switch e.Kind + " " + e.Version {
	case "dsse 0.0.1":
		var body struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Spec       struct {
				PayloadHash struct {
					Algorithm string `json:"algorithm"`
					Value     string `json:"value"`
				} `json:"payloadHash"`
				Signatures []struct {
					Signature string `json:"signature"`
					Verifier  string `json:"verifier"`
				} `json:"signatures"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(e.Body, &body); err != nil {
			return fmt.Errorf("reading the log entry: %w", err)
		}
		if body.Kind != e.Kind || body.APIVersion != e.Version {
			return errors.New("the log entry isn't the kind it says")
		}
		if body.Spec.PayloadHash.Algorithm != "sha256" || body.Spec.PayloadHash.Value != hex.EncodeToString(statement) {
			return errors.New("the log entry records another statement")
		}
		if len(body.Spec.Signatures) != 1 {
			return fmt.Errorf("the log entry records %d signatures, not one", len(body.Spec.Signatures))
		}
		if err := sameSignature(body.Spec.Signatures[0].Signature, sig); err != nil {
			return err
		}
		return samePEM(body.Spec.Signatures[0].Verifier, cert)
	case "dsse 0.0.2":
		var body struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Spec       struct {
				DSSEV002 struct {
					PayloadHash struct {
						Algorithm string `json:"algorithm"`
						Digest    string `json:"digest"`
					} `json:"payloadHash"`
					Signatures []struct {
						Content  string     `json:"content"`
						Verifier verifierV2 `json:"verifier"`
					} `json:"signatures"`
				} `json:"dsseV002"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(e.Body, &body); err != nil {
			return fmt.Errorf("reading the log entry: %w", err)
		}
		if body.Kind != e.Kind || body.APIVersion != e.Version {
			return errors.New("the log entry isn't the kind it says")
		}
		spec := body.Spec.DSSEV002
		hash, err := base64.StdEncoding.DecodeString(spec.PayloadHash.Digest)
		if err != nil || spec.PayloadHash.Algorithm != "SHA2_256" || !bytes.Equal(hash, statement) {
			return errors.New("the log entry records another statement")
		}
		if len(spec.Signatures) != 1 {
			return fmt.Errorf("the log entry records %d signatures, not one", len(spec.Signatures))
		}
		if err := sameSignature(spec.Signatures[0].Content, sig); err != nil {
			return err
		}
		return spec.Signatures[0].Verifier.is(cert)
	}
	return fmt.Errorf("log entries of kind %s %s aren't supported", e.Kind, e.Version)
}

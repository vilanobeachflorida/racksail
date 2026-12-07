package ai

import (
	"strings"
	"testing"
)

// The answers of the tools that hand out credentials keep them from the
// model, wherever in the answer they are: the join command that repeats a
// server's join token, the mesh's sign-up command with its key, a VPN
// peer's configuration and its QR code, and the link that signs in to
// Adminer.
func TestRedactorKeepsCredentialsOfAnswers(t *testing.T) {
	const (
		joinToken = "7d147fd6c391f1a3bb91288990f84c33e8eb0c558bdf7c37fdff9247fa54796b"
		meshKey   = "hskey-auth-sim000000001-02e4bc8131ab0c2030c783955850b8cb92c3b7a01f9d15aefda8ecb9193c43af"
		private   = "eOJQ41cuK19fpoVJa+r8rJxeDmAQEuC8aYq/rh7q51g="
		preshared = "nYHgRj9Kv5+6YpM2X4A++i4nnp46+S7LpNVYQ8oDhiA="
		public    = "q4hyBktuF/QwHGYhtX+fjElrkAPQUcAlMnEOK1w7Ww8="
		qr        = "iVBORw0KGgoAAAANSUhEUgAAAWgAAAFoEAAAAAAPHuJKAAAT30lEQVR4nOyawW5rOQxDycH7"
		ticket    = "V9o2RgtdYMXu5LxSn2bn58gM4ETIO68eCXmF7vWsdWU"
		invite    = "rsi_k3Jw9xQ2bV7mN4pL8sT1yU6cR0aE5dF3gH9jK2lZ4qX"
		apiToken  = "rsk_Zx8Cv7Bn6Mq5Wr4Et3Yu2Io1Pa0Sd9Fg8Hj7Kl6Lm5N"
	)
	for name, c := range map[string]struct {
		answer  string
		secrets []string
		kept    []string
	}{
		"a server's join token": {
			answer: `{"server":"srv_01m8t855pjf6es79nvnhy0jnyb","token":"` + joinToken + `","hub":"10.0.0.2:7443",` +
				`"fingerprint":"b30d85749a2650a0f420e5ece0bc4547c7c36f1635fe5e0fe4e9ce25313e0f5f",` +
				`"command":"sudo racksail agent join 10.0.0.2:7443 ` + joinToken + ` --fingerprint b30d85749a2650a0f420e5ece0bc4547c7c36f1635fe5e0fe4e9ce25313e0f5f"}`,
			secrets: []string{joinToken},
			kept:    []string{"sudo racksail agent join 10.0.0.2:7443 [secret-", "--fingerprint b30d85749a"},
		},
		"a mesh key": {
			answer: `{"key":{"id":1,"prefix":"hskey-auth-sim000000001","reusable":true,"key":"` + meshKey + `"},` +
				`"command":"tailscale up --login-server https://mesh.example.com --auth-key ` + meshKey + `"}`,
			secrets: []string{meshKey},
			kept:    []string{"tailscale up --login-server https://mesh.example.com --auth-key [secret-"},
		},
		"a VPN peer's configuration": {
			answer: `{"peer":"vpnpeer_01m8t855nhe3pv32e0zgc9525x","config":"[Interface]\nPrivateKey = ` + private + `\nAddress = 10.8.0.2/24\n\n` +
				`[Peer]\nPublicKey = ` + public + `\nPresharedKey = ` + preshared + `\nEndpoint = home.example.com:51820\n",` +
				`"qr":"data:image/png;base64,` + qr + `"}`,
			secrets: []string{private, preshared, qr},
			kept:    []string{"PublicKey = " + public, "Endpoint = home.example.com:51820", "PrivateKey=[secret-", "PresharedKey=[secret-"},
		},
		"a link that signs in to Adminer": {
			answer:  `{"url":"https://adminer-m288nnjg.server.example.com/?racksail-ticket=` + ticket + `","username":"aj53y46rf_app"}`,
			secrets: []string{ticket},
			kept:    []string{"https://adminer-m288nnjg.server.example.com/?racksail-ticket=[secret-", "aj53y46rf_app"},
		},
		"an account's owner's sign-in link": {
			answer: `{"changeSet":{"id":"chg_01m8t855pjf6es79nvnhy0jnyb","state":"applied"},"owner":{"username":"acme","email":"jo@example.com"},` +
				`"link":{"code":"` + invite + `","path":"/activate#` + invite + `","url":"https://panel.example.com/activate#` + invite + `",` +
				`"purpose":"activate","expiresAt":"2026-12-13T10:00:00Z"}}`,
			secrets: []string{invite, strings.TrimPrefix(invite, "rsi_")},
			kept:    []string{`"path":"/activate#[secret-`, `"url":"https://panel.example.com/activate#[secret-`, `"purpose":"activate"`, "jo@example.com"},
		},
	} {
		out := string(newRedactor().JSON([]byte(c.answer)))
		for _, s := range c.secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s: %s reached the model: %s", name, s, out)
			}
		}
		for _, k := range c.kept {
			if !strings.Contains(out, k) {
				t.Errorf("%s: %q is gone: %s", name, k, out)
			}
		}
	}

	// A secret a string gives away goes from the whole answer, whichever
	// of its fields is read first.
	for range 20 {
		answer := `{"authKey":"` + meshKey + `","command":"tailscale up --auth-key ` + meshKey + `"}`
		if out := string(newRedactor().JSON([]byte(answer))); strings.Contains(out, meshKey) {
			t.Fatalf("the key reached the model: %s", out)
		}
	}
	// Racksail's own tokens go wherever someone pastes them.
	if out := newRedactor().Text("My token is " + apiToken + ", what can it do?"); strings.Contains(out, apiToken) || !strings.Contains(out, "My token is [secret-1], what can it do?") {
		t.Errorf("a pasted token became %q", out)
	}

	// A secret found once stays out of what comes later in the
	// conversation too, and the same secret keeps its placeholder.
	r := newRedactor()
	first := string(r.JSON([]byte(`{"token":"` + joinToken + `"}`)))
	later := r.Text("Run sudo racksail agent join 10.0.0.2:7443 " + joinToken + " on the new server.")
	if strings.Contains(later, joinToken) || !strings.Contains(first, "[secret-1]") || !strings.Contains(later, "[secret-1]") {
		t.Errorf("first %s, later %s", first, later)
	}
	// What only shares a secret's name stays: a setting's key, and flags
	// and parameters that hold nothing secret.
	for _, text := range []string{"Use --token-file to read it from a file.", "https://example.com/docs?page=tokens", "PublicKey = " + public,
		"Visitors reach non-password-protected directories directly."} {
		if out := r.Text(text); out != text {
			t.Errorf("%q became %q", text, out)
		}
	}
	if out := string(r.JSON([]byte(`{"key":"notifications","value":"on"}`))); !strings.Contains(out, `"value":"on"`) {
		t.Errorf("JSON = %s", out)
	}
	if out := r.Text("the notifications setting"); out != "the notifications setting" {
		t.Errorf("a field's value that isn't a secret is replaced elsewhere: %s", out)
	}
}

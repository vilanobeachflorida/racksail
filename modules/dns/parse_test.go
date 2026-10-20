package dns

import (
	"strings"
	"testing"
)

// A zone file as BIND or cPanel writes it.
const bindZone = `; example.com, exported from the old server
$ORIGIN example.com.
$TTL 14400
@	86400	IN	SOA	ns1.oldhost.net. hostmaster.example.com. (
			2024061501 ; serial
			3600 1800 1209600 86400 )
@	86400	IN	NS	ns1.oldhost.net.
@	86400	IN	NS	ns2.oldhost.net.
@		IN	A	203.0.113.10
	IN	MX	10 mail
	IN	MX	20 mail.backup.example.net.
	IN	TXT	"v=spf1 a mx " "include:_spf.example.net ~all"
www	300	IN	CNAME	example.com.
mail		IN	A	203.0.113.25
ftp		IN	CNAME	www
_sip._tcp	IN	SRV	10 5 5060 sip
default._domainkey IN TXT "v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOC"
dev		IN	NS	ns1.devhost.example.net.
@		IN	CAA	0 issue "letsencrypt.org"
@		IN	RRSIG	A 13 2 14400 20241001000000 20240901000000 12345 example.com. abcd
@		IN	DNSKEY	257 3 13 mdsswUyr3DPW132mOi8V9xESWE8jTo0dxCjjnopKl+GqJxpVXckHAeF+KkxLbxILfDLUT0rAK9iUzy1L53eKGQ==
host		IN	HINFO	"PC" "Linux"
elsewhere.example.org. IN A 192.0.2.1
`

func TestParseZoneFile(t *testing.T) {
	z, err := ParseZoneFile("example.com", []byte(bindZone))
	if err != nil {
		t.Fatal(err)
	}
	if z.TTL != 14400 {
		t.Errorf("the zone's TTL is %d", z.TTL)
	}
	var got []string
	for _, r := range z.Records {
		got = append(got, r.Name+" "+string(r.Type)+" "+r.Value)
	}
	want := []string{
		"@ CAA 0 issue \"letsencrypt.org\"",
		"@ A 203.0.113.10",
		"@ MX 10 mail.example.com",
		"@ MX 20 mail.backup.example.net",
		"@ TXT v=spf1 a mx include:_spf.example.net ~all",
		"default._domainkey TXT v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOC",
		"dev NS ns1.devhost.example.net",
		"ftp CNAME www.example.com",
		"mail A 203.0.113.25",
		"_sip._tcp SRV 10 5 5060 sip.example.com",
		"www CNAME example.com",
	}
	SortImported(z.Records)
	if strings.Join(got, "\n") != strings.Join(sortedNames(want), "\n") {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(sortedNames(want), "\n"))
	}
	for _, r := range z.Records {
		if r.Name == "www" && r.TTL != 300 {
			t.Errorf("www kept the TTL %d", r.TTL)
		}
		if r.Name == "mail" && r.TTL != 0 {
			t.Errorf("mail has the zone's TTL written out: %d", r.TTL)
		}
	}
	if strings.Join(z.Nameservers, " ") != "ns1.oldhost.net ns2.oldhost.net" {
		t.Errorf("the old name servers: %v", z.Nameservers)
	}
	skipped := map[string]bool{}
	for _, s := range z.Skipped {
		skipped[s.Type] = true
	}
	for _, typ := range []string{"RRSIG", "DNSKEY", "HINFO", "A"} {
		if !skipped[typ] {
			t.Errorf("the %s record wasn't left out: %+v", typ, z.Skipped)
		}
	}
}

// sortedNames orders lines of name, type and value as SortImported does.
func sortedNames(lines []string) []string {
	var recs []ImportedRecord
	for _, l := range lines {
		f := strings.SplitN(l, " ", 3)
		recs = append(recs, ImportedRecord{Name: f[0], Type: RecordType(f[1]), Value: f[2]})
	}
	SortImported(recs)
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Name + " " + string(r.Type) + " " + r.Value
	}
	return out
}

func TestParseZoneFileRefuses(t *testing.T) {
	for name, file := range map[string]string{
		"an include":       "$INCLUDE /etc/passwd\n",
		"a broken record":  "@ IN A not-an-address\n",
		"an unknown class": "@ 3600 XX A 192.0.2.1\n",
	} {
		if _, err := ParseZoneFile("example.com", []byte(file)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	if _, err := ParseZoneFile("not a zone", []byte("")); err == nil {
		t.Error("a zone without a valid name was read")
	}
	if _, err := ParseZoneFile("example.com", make([]byte, MaxZoneFile+1)); err == nil {
		t.Error("a file over the limit was read")
	}
}

func TestParseTTL(t *testing.T) {
	for in, want := range map[string]uint32{"3600": 3600, "1h": 3600, "1d12h": 129600, "2w": 1209600, "90m": 5400} {
		if got, ok := parseTTL(in); !ok || got != want {
			t.Errorf("%s: %d, %v", in, got, ok)
		}
	}
	if _, ok := parseTTL("1y"); ok {
		t.Error("1y is a TTL")
	}
}

// Zone files come from outside, so the parser must never panic and never
// return records zones here can't hold.
func FuzzParseZoneFile(f *testing.F) {
	f.Add([]byte(bindZone))
	f.Add([]byte("$TTL 300\n@ IN TXT \"a\\\"b\" \"\\065\"\n"))
	f.Add([]byte("$ORIGIN sub.example.com.\nwww IN CNAME @\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		z, err := ParseZoneFile("example.com", data)
		if err != nil {
			return
		}
		for _, r := range z.Records {
			if !validRelativeName(r.Name) {
				t.Fatalf("the parser returned the name %q", r.Name)
			}
			if _, err := NormalizeValue(r.Type, r.Value); err != nil {
				t.Fatalf("the parser returned the %s value %q: %v", r.Type, r.Value, err)
			}
		}
	})
}

func TestParseErrorsAreShort(t *testing.T) {
	long := strings.Repeat("x", 800<<10)
	_, err := ParseZoneFile("example.com", []byte("www 3600 IN A "+long+"\n"))
	if err == nil {
		t.Fatal("a bad address was read")
	}
	msg := ErrBadZoneFile.New("reason", err.Error()).Error()
	if len(msg) > 300 || strings.Count(strings.ToLower(msg), "can't be read") != 1 || strings.Contains(msg, "dns:") || !strings.Contains(msg, "at line: 1") {
		t.Errorf("the message is %d bytes: %.400s", len(msg), msg)
	}
}

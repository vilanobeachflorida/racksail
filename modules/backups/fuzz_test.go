package backups

import (
	"strings"
	"testing"
)

// What an SSH server answers ssh-keyscan with is outside input: only keys
// in the form known_hosts takes come out, each with a fingerprint.
func FuzzParseKeyscan(f *testing.F) {
	f.Add([]byte("backup.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"))
	f.Add([]byte("# comment\nhost ssh-rsa AAAA=\nhost ecdsa-sha2-nistp256 ;rm -rf /\n"))
	f.Fuzz(func(t *testing.T, out []byte) {
		for _, k := range parseKeyscan(out) {
			if !hostKeyPattern.MatchString(k.Key) || !strings.HasPrefix(k.Fingerprint, "SHA256:") || strings.ContainsAny(k.Key, "\n\r") {
				t.Fatalf("a key that can't be pinned came out: %+v", k)
			}
		}
	})
}

// restic's answers are read without trusting their shape: nothing it
// prints makes a backup look taken without a summary naming its snapshot.
func FuzzResticOutput(f *testing.F) {
	f.Add([]byte(`{"message_type":"summary","snapshot_id":"9f2c4e1a00112233","data_added_packed":5}`))
	f.Add([]byte(`{"message_type":"error","error":{"message":"denied"},"item":"/x"}` + "\n" + `[{"remove":[{"id":"aa"}]}]`))
	f.Add([]byte(`{"struct_type":"node","name":"a","type":"file","path":"/a"}`))
	f.Fuzz(func(t *testing.T, out []byte) {
		if sum, _, err := parseBackup(out, out); err == nil && !snapshotIDPattern.MatchString(sum.SnapshotID) {
			t.Fatalf("a backup without a snapshot ID was taken as done: %+v", sum)
		}
		_, _ = parseRestore(out)
		if entries, _, err := parseLs(out, 10); err == nil && len(entries) > 10 {
			t.Fatalf("listing past its limit: %d entries", len(entries))
		}
		_, _, _ = parseForget(out)
		_ = lastLine(out)
	})
}

// A key typed back is read whatever was typed: only a key whose checksum
// matches comes out, written as Racksail writes keys.
func FuzzNormalizeKey(f *testing.F) {
	key, _ := newBackupKey()
	f.Add(key)
	f.Add(strings.ToLower(strings.ReplaceAll(key, "-", " ")))
	f.Add("oooo-llll")
	f.Fuzz(func(t *testing.T, typed string) {
		got, ok := normalizeKey(typed)
		if !ok {
			return
		}
		again, ok2 := normalizeKey(got)
		if !ok2 || again != got || len(strings.Split(got, "-")) != keyGroups {
			t.Fatalf("%q came out as %q, which reads back as %q", typed, got, again)
		}
	})
}

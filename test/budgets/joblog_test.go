package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// archiveError is the error the archive job fails with when its manifest
// doesn't pass the archive's checks: a mailbox's mail at each of paths,
// and the account's site at site.
func archiveError(t *testing.T, site string, paths ...string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("data"))
	m := &capabilities.ArchiveManifest{
		Format: capabilities.ArchiveFormat, CreatedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
		Source:  capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Version: "1.0.0"},
		Account: capabilities.ArchivedAccount{Slug: "cust001"},
	}
	content := func(typ capabilities.ContentType, key, name, path string, format capabilities.ContentFormat) {
		m.Contents = append(m.Contents, capabilities.ArchiveContent{Type: typ, Item: key, Name: name, Path: path, Format: format, SHA256: hex.EncodeToString(sum[:]), Size: 4})
	}
	for i, p := range paths {
		address := fmt.Sprintf("box%d@cust001.example.com", i)
		m.Items = append(m.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemMailbox, Key: "mailbox:" + address, Title: address,
			Mailbox: &capabilities.MailboxItem{Address: address},
			Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir}},
		})
		content(capabilities.ContentMailbox, "mailbox:"+address, "mail", p, capabilities.FormatMaildir)
	}
	m.Items = append(m.Items, capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: "site:cust001.example.com", Title: "cust001.example.com",
		Site: &capabilities.SiteItem{Domain: "cust001.example.com", Runtime: "php", RuntimeVersion: "8.4"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
	})
	content(capabilities.ContentFiles, "site:cust001.example.com", "files", site, capabilities.FormatTar)
	err := m.Validate()
	if err == nil {
		return ""
	}
	// As modules/backups/archive.go wraps it.
	return fmt.Errorf("the archive's manifest: %w", err).Error()
}

// sampleFaults stand for faults of the product's that the harness names
// until they're fixed: here mailboxes' data named with an @ in an
// account's archive, which the archive's checks refuse although nothing
// else is wrong with it.
var sampleFaults = []fault{{
	Type: "backups.archive",
	Error: regexp.MustCompile(`^the archive's manifest: the document doesn't match the archive schema: jsonschema validation failed with '[^'\n]*'` +
		`(\n- at '/contents/[0-9]+/path': 'data/mail/[^'/@\n]+@[^'/\n]+\.tar' does not match pattern '[^'\n]*')+$`),
	Why: "the archive schema refuses the paths the export writes for mailboxes' data",
}}

func archiveJob(logged string) failedJob {
	return failedJob{ID: "job_1", Type: "backups.archive", Title: "Make an archive of the account", Error: "The server ran into an unexpected error.", Logged: logged}
}

// A fault the harness names excuses only its own error: an archive whose
// manifest has nothing wrong with it but mailboxes' data named with an @.
// Any other failure of an archive fails the run.
func TestOnlyTheKnownFaultIsExcused(t *testing.T) {
	if got := archiveError(t, "data/web/cust001.example.com.tar.zst", "data/mail/cust001.example.com/box0.tar"); got != "" {
		t.Fatalf("the manifest the fault would leave has a fault of its own: %s", got)
	}
	known := archiveError(t, "data/web/cust001.example.com.tar.zst", "data/mail/box0@cust001.example.com.tar", "data/mail/box1@cust001.example.com.tar")
	if known == "" {
		t.Fatal("the archive's checks take a mailbox's data named with an @")
	}
	if f, ok := knownFault(archiveJob(known), sampleFaults); !ok || !strings.Contains(f.Why, "archive schema") {
		t.Errorf("the known fault isn't excused:\n%s", known)
	}
	for what, job := range map[string]failedJob{
		"an archive whose site is named so the schema refuses it too": archiveJob(archiveError(t, "data/web/cust 001.tar", "data/mail/box0@cust001.example.com.tar")),
		"an archive whose site can't be packed":                       archiveJob("packing cust001.example.com: making data/web: too many levels of symbolic links"),
		"an archive whose job logged nothing":                         archiveJob(""),
		"another job failing with the fault's error":                  {ID: "job_2", Type: "backups.run", Title: "Back up the server", Error: "The server ran into an unexpected error.", Logged: known},
	} {
		if _, ok := knownFault(job, sampleFaults); ok {
			t.Errorf("%s is excused as the known fault: %s", what, job.Logged)
		}
	}
}

// racksail dev logs a job that fails through an error of the panel's own
// with the error, which the job itself doesn't show; the harness reads it
// from the log, whichever format the panel logs in.
func TestFailedJobsAreExplainedFromTheLog(t *testing.T) {
	known := archiveError(t, "data/web/cust001.example.com.tar.zst", "data/mail/box0@cust001.example.com.tar")
	var log bytes.Buffer
	fmt.Fprintf(&log, "\n--- %s racksail dev --addr 127.0.0.1:1 --data /tmp/x --fresh\n", time.Now().Format(time.RFC3339))
	text := slog.New(slog.NewTextHandler(&log, nil))
	text.Info("module turned on", "module", "backups")
	text.Error("job failed", "job", "job_1", "type", "backups.archive", "error", fmt.Errorf("%s", known))
	log.WriteString(`{"level":"info","ts":1764547200.5,"logger":"tls","msg":"cleaning storage unit"}` + "\n")
	slog.New(slog.NewJSONHandler(&log, nil)).Error("job failed", "job", "job_2", "type", "web.deploy", "error", fmt.Errorf("the disk is full"))
	text.Error("job failed", "type", "web.deploy", "error", "a record without the job's ID")

	path := filepath.Join(t.TempDir(), "core.log")
	if err := os.WriteFile(path, log.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	failed := []failedJob{archiveJob(""), {ID: "job_2", Type: "web.deploy", Title: "Deploy shop", Error: "The server ran into an unexpected error."}, {ID: "job_3", Type: "web.deploy", Title: "Deploy blog", Error: "The disk is full."}}
	if err := explain(failed, path); err != nil {
		t.Fatal(err)
	}
	if failed[0].Logged != known || failed[1].Logged != "the disk is full" || failed[2].Logged != "" {
		t.Errorf("explained %+v", failed)
	}
	c := jobsCheck(failed, sampleFaults)
	if c.Passed || c.Measured != "2 failed, 1 through known faults" || !strings.Contains(c.Detail, "Deploy shop (web.deploy, job_2): The server ran into an unexpected error. (racksail dev logged: the disk is full)") ||
		!strings.Contains(c.Detail, "Make an archive of the account (backups.archive, job_1): The server ran into an unexpected error., through a known fault") {
		t.Errorf("the check: %+v", c)
	}
	if err := explain(nil, filepath.Join(t.TempDir(), "absent.log")); err != nil {
		t.Errorf("explaining no failed jobs reads the log: %v", err)
	}
}

func TestLogRecordsAreRead(t *testing.T) {
	for line, want := range map[string]map[string]string{
		`time=2026-11-30T12:00:00.000Z level=ERROR msg="job failed" job=job_1 error="a \"quoted\" word\nand a line"`: {
			"time": "2026-11-30T12:00:00.000Z", "level": "ERROR", "msg": "job failed", "job": "job_1", "error": "a \"quoted\" word\nand a line",
		},
		`{"msg":"job failed","job":"job_1","attempt":2}`:      {"msg": "job failed", "job": "job_1"},
		`--- 2026-11-30T12:00:00Z racksail dev --data=/tmp/x`: {},
		`time=2026-11-30T12:00:00.000Z msg="cut off`:          {"time": "2026-11-30T12:00:00.000Z"},
		`{"msg": "cut off`: {},
	} {
		got := logRecord(line)
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", line, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s is %q, want %q", line, k, got[k], v)
			}
		}
	}
}

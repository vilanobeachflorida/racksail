package dns

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestLedgerKnowsWhatFilesHold(t *testing.T) {
	rec := func(rev int64, typ RecordType, addrs ...string) *store.Object[RecordSpec, RecordStatus] {
		r := &store.Object[RecordSpec, RecordStatus]{Spec: RecordSpec{Name: "www", Type: typ, Value: "example.net"}}
		r.ID, r.Revision, r.Status.Addresses = "rec_1", rev, addrs
		return r
	}
	var l ledger
	in := PublishZoneInput{Zone: "example.com", Content: "file one"}
	if l.serves("example.com", rec(1, TypeA)) {
		t.Fatal("a zone never published serves its records")
	}
	l.expect(in, map[store.ID]string{"rec_1": recordStamp(rec(1, TypeA))})
	if l.serves("example.com", rec(1, TypeA)) {
		t.Error("a file that was only planned serves its records")
	}
	l.published(in)
	if !l.serves("example.com", rec(1, TypeA)) || l.serves("example.com", rec(2, TypeA)) {
		t.Error("the file serves the record as it was, and only that")
	}
	gone := rec(2, TypeA)
	now := time.Now()
	gone.DeletedAt = &now
	if l.serves("example.com", gone) {
		t.Error("a file that holds a deleted record serves its deletion")
	}

	// An ALIAS record's file depends on the addresses it was flattened to.
	alias := PublishZoneInput{Zone: "example.com", Content: "file two"}
	l.expect(alias, map[store.ID]string{"rec_1": recordStamp(rec(1, TypeALIAS, "192.0.2.1"))})
	l.published(alias)
	if !l.serves("example.com", rec(1, TypeALIAS, "192.0.2.1")) || l.serves("example.com", rec(1, TypeALIAS, "192.0.2.2")) {
		t.Error("an ALIAS with other addresses is served")
	}

	// A file nobody planned, or a failed one, leaves the zone unknown.
	l.published(PublishZoneInput{Zone: "example.com", Content: "by hand"})
	if l.serves("example.com", rec(1, TypeALIAS, "192.0.2.1")) {
		t.Error("an unplanned file serves records")
	}
	for range maxExpected + 1 {
		l.expect(PublishZoneInput{Zone: "example.net", Content: time.Now().String()}, nil)
	}
	if len(l.expected) > maxExpected {
		t.Errorf("%d files wait for steps that never run", len(l.expected))
	}
}

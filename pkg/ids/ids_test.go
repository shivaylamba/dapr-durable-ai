package ids

import (
	"regexp"
	"testing"
)

var instanceRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

func TestInstanceIDsUseOnlyCharactersDaprAccepts(t *testing.T) {
	doc := NewDocID()
	for _, id := range []string{IngestInstance(doc, `"abc-123"`), DeleteInstance(doc), NewRunID()} {
		if !instanceRe.MatchString(id) {
			t.Errorf("instance ID %q has characters Dapr rejects", id)
		}
	}
}

func TestIngestInstanceIsStablePerVersion(t *testing.T) {
	if IngestInstance("d1", "e1") != IngestInstance("d1", `"e1"`) {
		t.Error("quoted and unquoted ETags must map to the same instance")
	}
	if IngestInstance("d1", "e1") == IngestInstance("d1", "e2") {
		t.Error("a new version must get a new instance")
	}
}

func TestSafeNameAndTenant(t *testing.T) {
	if got := SafeName(`../../etc/pass wd?.md`); got != "pass_wd_.md" {
		t.Errorf("SafeName = %q", got)
	}
	for _, bad := range []string{"", "A", "acme corp", "../x", "-lead"} {
		if ValidTenant(bad) {
			t.Errorf("tenant %q should be rejected", bad)
		}
	}
	if !ValidTenant("acme-co-2") {
		t.Error("valid tenant rejected")
	}
}

package webhook_test

import (
	"testing"

	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestSelectCorrelationTag(t *testing.T) {
	tag := webhook.SelectCorrelationTag([]string{
		"unrelated",
		":missing-origin",
		"2pm-web:verification:welcome:email-id",
		testutil.CorrelationTag,
	})
	if tag == nil {
		t.Fatal("no correlation tag selected")
	}
	if tag.Raw != "2pm-web:verification:welcome:email-id" ||
		tag.Origin != "2pm-web" || tag.Kind != "verification:welcome" || tag.ID != "email-id" {
		t.Fatalf("unexpected tag: %+v", tag)
	}
}

func TestSelectCorrelationTagRequiresAllSegments(t *testing.T) {
	for _, tags := range [][]string{
		nil,
		{"unrelated"},
		{"origin:missing-id:"},
		{":kind:id"},
		{"origin::id"},
	} {
		if tag := webhook.SelectCorrelationTag(tags); tag != nil {
			t.Fatalf("selected invalid tag from %v: %+v", tags, tag)
		}
	}
}

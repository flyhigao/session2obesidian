package knowledge

import (
	"testing"

	"github.com/flyhigao/session2obesidian/internal/model"
)

func TestSyncJSONFieldDoesNotTriggerDataSyncTag(t *testing.T) {
	v := DefaultVocab(nil)
	msgs := []model.Message{{ID: "m1", Text: `{"hw":"RD15","sync":false,"code":0}`}}
	for _, m := range Detect(msgs, v) {
		if m.Concept.ID == "data-sync" {
			t.Fatalf("JSON field sync must not match data-sync concept: %+v", m)
		}
	}
}

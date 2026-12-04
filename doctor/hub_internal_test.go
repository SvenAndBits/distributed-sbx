package doctor

import (
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// The doctor declares its own shape for the hub's node listing rather than
// importing hubd's storage layer. That is only safe while the two agree, and
// agreement has to be checked in both directions.
//
// In package rather than beside the other hub tests, because the doctor's own
// type is unexported — and checking only hubd's side is what the first version
// of this did, which would have passed a typo in the doctor's own tags. A
// mistyped `lastSeenAt` makes every finding say the hub has never heard from
// the node; a mistyped `connected` makes every node look disconnected. Both are
// silent.
func TestTheDoctorAndTheHubNameTheSameFields(t *testing.T) {
	ours := jsonNames(reflect.TypeOf(hubNode{}))
	theirs := jsonNames(reflect.TypeOf(api.NodeView{}))

	for name := range ours {
		if !theirs[name] {
			t.Errorf("the doctor reads %q and hubd's NodeView does not have it", name)
		}
	}

	if len(ours) == 0 {
		t.Fatal("the doctor's node type names no fields, so this test asserts nothing")
	}
}

// jsonNames is what a struct marshals to, following embedded structs the way
// encoding/json does.
func jsonNames(t reflect.Type) map[string]bool {
	names := map[string]bool{}
	collectNames(t, names)

	return names
}

func collectNames(t reflect.Type, into map[string]bool) {
	for i := range t.NumField() {
		field := t.Field(i)

		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			collectNames(field.Type, into)

			continue
		}

		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			into[name] = true
		}
	}
}

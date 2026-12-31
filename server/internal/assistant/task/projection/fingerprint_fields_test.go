package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestFingerprintCoversAllTaskSummaryFields ensures every exported field on assistantwire.TaskSummary
// contributes to Fingerprint so newly added wire fields can never silently bypass ETag invalidation.
func TestFingerprintCoversAllTaskSummaryFields(t *testing.T) {
	var base assistantwire.TaskSummary
	baseFP := Fingerprint(base)

	typ := reflect.TypeOf(base)
	nonZeroTime := time.Date(2026, 4, 1, 12, 34, 56, 789, time.UTC)

	for i := range typ.NumField() {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		mut := base
		fv := reflect.ValueOf(&mut).Elem().Field(i)
		switch fv.Kind() {
		case reflect.String:
			fv.SetString("changed-" + field.Name)
		case reflect.Bool:
			fv.SetBool(true)
		case reflect.Int64:
			fv.SetInt(42)
		case reflect.Uint8:
			fv.SetUint(1)
		case reflect.Struct:
			if fv.Type() == reflect.TypeOf(time.Time{}) {
				fv.Set(reflect.ValueOf(nonZeroTime))
			} else {
				t.Fatalf("unhandled struct field %s (%s): add it to TestFingerprintCoversAllTaskSummaryFields and Fingerprint", field.Name, fv.Type())
			}
		case reflect.Pointer:
			fv.Set(reflect.New(fv.Type().Elem()))
		default:
			t.Fatalf("unhandled field %s (%s): add it to TestFingerprintCoversAllTaskSummaryFields and Fingerprint", field.Name, fv.Type())
		}
		if Fingerprint(mut) == baseFP {
			t.Errorf("TaskSummary.%s (%s) did not change Fingerprint", field.Name, field.Type)
		}
	}
}

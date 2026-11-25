package sandbox

import (
	"reflect"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestExpressionMarshalYAMLPreservesEveryOperator(t *testing.T) {
	checkout := checkoutWith(t, map[string]string{"input.txt": "tracked contents"})
	for _, document := range []string{
		`"01"`,
		`{$const: "01"}`,
		`{$const: ""}`,
		`{$hashFiles: {files: [input.txt]}}`,
		`{$hashFiles: {files: [input.txt], length: 12}}`,
		`{$concat: ["image:", {$hashFiles: {files: [input.txt], length: 12}}, {$concat: ["-", "01"]}]}`,
	} {
		t.Run(document, func(t *testing.T) {
			before := decodeExpression(t, document)
			// Map entries are deliberately unaddressable: build args must use the
			// marshaler just as the image field does.
			encoded, err := yaml.Marshal(map[string]Expression{"ARG": *before})
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]Expression
			if err := yaml.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			after := decoded["ARG"]
			if !reflect.DeepEqual(before.node, after.node) {
				t.Fatalf("expression lost operands: %s", encoded)
			}
			want, err := before.Evaluate(t.Context(), checkout, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := after.Evaluate(t.Context(), checkout, nil)
			if err != nil || got != want {
				t.Fatalf("evaluation changed: %q != %q (%v)", got, want, err)
			}
		})
	}
	encoded, err := yaml.Marshal(Expression{})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "null\n" {
		t.Fatalf("absent expression = %q", encoded)
	}
	var absent Expression
	if err := yaml.Unmarshal(encoded, &absent); err != nil || !absent.IsZero() {
		t.Fatalf("absent expression round trip: %+v %v", absent, err)
	}
}

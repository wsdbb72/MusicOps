package aiclient

import (
	"errors"
	"testing"
)

// A JSON null decodes to false for a bool, which must not be read as the model
// saying "not ambiguous".
func TestParseChoiceRejectsNullAmbiguous(t *testing.T) {
	_, err := parseChoice(`{"candidate_id":"c1","confidence":0.9,"ambiguous":null,"reason":"looks right"}`)
	if err == nil || !errors.Is(err, ErrContract) {
		t.Fatalf("null ambiguous accepted: %v", err)
	}
	ok, err := parseChoice(`{"candidate_id":"c1","confidence":0.9,"ambiguous":false,"reason":"looks right"}`)
	if err != nil || ok.Ambiguous {
		t.Fatalf("explicit false rejected: %+v %v", ok, err)
	}
	ok, err = parseChoice(`{"candidate_id":"c1","confidence":0.9,"ambiguous":true,"reason":"two candidates"}`)
	if err != nil || !ok.Ambiguous {
		t.Fatalf("explicit true rejected: %+v %v", ok, err)
	}
}

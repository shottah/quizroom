package format

import (
	"encoding/json"
	"reflect"
	"testing"
)

func paperChoose(stem string) Question {
	q := good(stem)
	q.Kind = Choose
	q.Options = []Option{opt("A", true), opt("B", true), opt("C", false), opt("D", false), opt("E", false)}
	return q
}

func TestValidatePart(t *testing.T) {
	ask := PartAsk{Topic: "docker", Single: 3, Choose: 1, DifficultyMin: 4, DifficultyMax: 8}

	tagged := good("Single with tags?")
	tagged.Options[0].Mistake = "m5" // on a correct option: cleared
	tagged.Options[1].Mistake = "m5"
	tagged.Options[2].Mistake = "n1"
	tagged.Options[3].Mistake = "m999"

	multi := good("A multi question?")
	multi.Kind = Multi
	low := good("Too easy?")
	low.Difficulty = 2
	held := good("An existing question?")
	writtenQ := good("Already on the paper?")

	r := PaperReply{Questions: []Question{
		tagged, good("Second single?"), good("Third single?"),
		paperChoose("First choose?"), paperChoose("Second choose?"),
		multi, low, held, writtenQ,
	}}
	k := known()
	k.Mistakes["m5"] = true
	written := map[string]bool{StemKey("Already on the paper?"): true}

	accepted, dropped := ValidatePart(r, ask, k, written)

	singles, chooses := 0, 0
	for _, q := range accepted {
		if q.Kind == Single {
			singles++
		} else {
			chooses++
		}
	}
	if singles != 3 || chooses != 1 {
		t.Fatalf("accepted %d singles, %d chooses", singles, chooses)
	}
	var got []string
	for _, d := range dropped {
		got = append(got, d.Reason)
	}
	want := []string{ReasonExtra, ReasonPaperKind, ReasonRange, ReasonDuplicate, ReasonDuplicate}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dropped %v, want %v", got, want)
	}
	tags := []string{accepted[0].Options[0].Mistake, accepted[0].Options[1].Mistake, accepted[0].Options[2].Mistake, accepted[0].Options[3].Mistake}
	if !reflect.DeepEqual(tags, []string{"", "m5", "", ""}) {
		t.Fatalf("tags %v", tags)
	}
	if tagged.Options[2].Mistake != "n1" {
		t.Fatal("input was modified")
	}
	if len(written) != 1 {
		t.Fatal("written was modified")
	}
}

func TestValidatePartWrongTopicAndRepeat(t *testing.T) {
	ask := PartAsk{Topic: "docker", Single: 5, DifficultyMin: 1, DifficultyMax: 10}
	other := good("Other topic?")
	other.Topic, other.Subtopic = "kubernetes", "workloads"
	accepted, dropped := ValidatePart(PaperReply{Questions: []Question{other, good("Same?"), good("same?")}}, ask, known(), nil)
	if len(accepted) != 1 || len(dropped) != 2 || dropped[0].Reason != ReasonUnknown || dropped[1].Reason != ReasonDuplicate {
		t.Fatalf("accepted %d, dropped %v", len(accepted), dropped)
	}
}

func TestPaperSchemaKinds(t *testing.T) {
	raw, err := PaperSchema()
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	items := s["properties"].(map[string]any)["questions"].(map[string]any)["items"].(map[string]any)
	kind := items["properties"].(map[string]any)["kind"].(map[string]any)
	if got := toStrings(kind["enum"]); !reflect.DeepEqual(got, []string{"single", "choose"}) {
		t.Fatalf("kind enum = %v", got)
	}
}

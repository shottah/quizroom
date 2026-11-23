package format

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

// debriefAsk asks for look-alikes of questions 2 (docker › compose, single)
// and 5 (docker › images, Choose-N) of a paper of 6 questions.
func debriefAsk(first bool) DebriefAsk {
	return DebriefAsk{Paper: 6, First: first, Misses: []Miss{
		{Position: 2, Topic: "docker", Subtopic: "compose", Kind: Single},
		{Position: 5, Topic: "docker", Subtopic: "images", Kind: Choose},
	}}
}

// forImages is a valid look-alike of question 5: Choose-N in docker › images.
func forImages(stem string) Question {
	q := paperChoose(stem)
	q.Subtopic = "images"
	return q
}

func likeOf(mirrors int, q Question) LookAlike { return LookAlike{Mirrors: mirrors, Question: q} }

func dropReasons(ds []Dropped) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.Reason)
	}
	return out
}

func tagsOf(q Question) []string {
	out := []string{}
	for _, o := range q.Options {
		out = append(out, o.Mistake)
	}
	return out
}

func TestValidateDebrief(t *testing.T) {
	t.Run("the debrief text is kept on the first call only, cut to MaxDebrief", func(t *testing.T) {
		long := "  " + strings.Repeat("é", MaxDebrief) + "TAIL"
		c := ValidateDebrief(DebriefReply{Debrief: long}, debriefAsk(true), known())
		if c.Debrief != strings.Repeat("é", MaxDebrief) {
			t.Fatalf("the first call's debrief has %d runes, want %d without the spaces and the tail", utf8.RuneCountInString(c.Debrief), MaxDebrief)
		}
		c = ValidateDebrief(DebriefReply{Debrief: "Read the qualifiers first."}, debriefAsk(false), known())
		if c.Debrief != "" || len(c.Dropped) != 0 {
			t.Fatalf("a later call's debrief is ignored: %+v", c)
		}
	})

	t.Run("disputes are kept on the first call, for a question in the paper, with a reason, one per question", func(t *testing.T) {
		r := DebriefReply{Disputes: []DisputeReply{
			{Question: 4, Reason: "Option C also meets the requirements."},
			{Question: 0, Reason: "there's no question 0"},
			{Question: 7, Reason: "the paper has 6 questions"},
			{Question: 3, Reason: "  "},
			{Question: 2, Reason: strings.Repeat("x", MaxDispute+1)},
			{Question: 4, Reason: "a second dispute of question 4"},
			{Question: 6, Reason: strings.Repeat("x", MaxDispute)},
		}}
		c := ValidateDebrief(r, debriefAsk(true), known())
		if want := []DisputeReply{r.Disputes[0], r.Disputes[6]}; !reflect.DeepEqual(c.Disputes, want) {
			t.Fatalf("kept %+v, want %+v", c.Disputes, want)
		}
		want := []string{ReasonNoQuestion, ReasonNoQuestion, ReasonNoQuestion, ReasonNoQuestion, ReasonNoQuestion}
		if got := dropReasons(c.Dropped); !reflect.DeepEqual(got, want) {
			t.Fatalf("dropped %v, want %v", got, want)
		}
		if c.Dropped[0].What != "dispute: question 0" {
			t.Fatalf("What = %q", c.Dropped[0].What)
		}
		if later := ValidateDebrief(r, debriefAsk(false), known()); len(later.Disputes) != 0 || len(later.Dropped) != 0 {
			t.Fatalf("a later call's disputes are ignored: %+v", later)
		}
	})

	t.Run("a mistake names a miss this call asks for, with a unique key and short texts", func(t *testing.T) {
		r := DebriefReply{NewMistakes: []ExamMistake{
			{Key: "n1", Question: 2, Belief: "depends_on waits until a service is ready", Correction: "only with condition: service_healthy"},
			{Key: "n2", Question: 3, Belief: "question 3 wasn't missed", Correction: "c"},
			{Key: "n1", Question: 5, Belief: "a key used twice", Correction: "c"},
			{Key: "m1", Question: 5, Belief: "a key that isn't n and a number", Correction: "c"},
			{Key: "n3", Question: 5, Belief: strings.Repeat("b", MaxMistake+1), Correction: "c"},
			{Key: "n4", Question: 5, Belief: "no correction", Correction: " "},
			{Key: "n5", Question: 5, Belief: "a changed COPY keeps the layer cache", Correction: strings.Repeat("c", MaxMistake)},
		}}
		c := ValidateDebrief(r, debriefAsk(false), known())
		if want := []ExamMistake{r.NewMistakes[0], r.NewMistakes[6]}; !reflect.DeepEqual(c.Mistakes, want) {
			t.Fatalf("kept %+v, want %+v", c.Mistakes, want)
		}
		want := []string{ReasonNotMissed, ReasonFormat, ReasonFormat, ReasonFormat, ReasonFormat}
		if got := dropReasons(c.Dropped); !reflect.DeepEqual(got, want) {
			t.Fatalf("dropped %v, want %v", got, want)
		}
		if c.Dropped[0].What != "mistake: question 3 wasn't missed" {
			t.Fatalf("What = %q", c.Dropped[0].What)
		}
	})

	t.Run("a miss gets one new mistake in the whole debrief, and an earlier call's keys tag look-alikes", func(t *testing.T) {
		ask := debriefAsk(false)
		ask.Explained = map[int]string{2: "c1:n1"}
		q := good("Which compose setting waits for a healthy database?")
		q.Options[1].Mistake = "c1:n1" // an earlier call's mistake: kept
		q.Options[2].Mistake = "c9:n9" // no earlier call's: cleared
		q.Options[3].Mistake = "n2"    // a dropped second mistake's key: cleared
		q5 := forImages("Which two keep the image small?")
		q5.Options[2].Mistake = "n4"
		r := DebriefReply{
			NewMistakes: []ExamMistake{
				{Key: "n2", Question: 2, Belief: "question 2 has an earlier call's mistake", Correction: "c"},
				{Key: "n3", Question: 5, Belief: " ", Correction: "a blank belief doesn't use question 5 up"},
				{Key: "n4", Question: 5, Belief: "a changed COPY keeps the layer cache", Correction: "it rebuilds that layer and the ones after"},
				{Key: "n5", Question: 5, Belief: "a second belief for question 5", Correction: "c"},
			},
			LookAlikes: []LookAlike{likeOf(2, q), likeOf(5, q5)},
		}
		c := ValidateDebrief(r, ask, known())
		if len(c.Mistakes) != 1 || c.Mistakes[0].Key != "n4" {
			t.Fatalf("kept %+v", c.Mistakes)
		}
		want := []string{ReasonSecondMistake, ReasonFormat, ReasonSecondMistake}
		if got := dropReasons(c.Dropped); !reflect.DeepEqual(got, want) {
			t.Fatalf("dropped %v, want %v", got, want)
		}
		if got, want := tagsOf(c.LookAlikes[0].Question), []string{"", "c1:n1", "", ""}; !reflect.DeepEqual(got, want) {
			t.Fatalf("tags %v, want %v", got, want)
		}
		if got, want := tagsOf(c.LookAlikes[1].Question), []string{"", "", "n4", "", ""}; !reflect.DeepEqual(got, want) {
			t.Fatalf("tags %v, want %v", got, want)
		}
		if len(ask.Explained) != 1 {
			t.Fatal("ValidateDebrief must not modify the ask")
		}
	})

	t.Run("a look-alike mirrors a miss this call asks for, one per miss", func(t *testing.T) {
		r := DebriefReply{LookAlikes: []LookAlike{
			likeOf(2, good("Which compose setting waits for a healthy database?")),
			likeOf(3, good("Question 3 wasn't missed?")),
			likeOf(2, good("A second look-alike of question 2?")),
			likeOf(5, forImages("Two options the same?")),
			likeOf(5, forImages("Which two keep the image small?")),
		}}
		r.LookAlikes[3].Question.Options[3].Text = "C"
		c := ValidateDebrief(r, debriefAsk(true), known())
		if len(c.LookAlikes) != 2 || c.LookAlikes[0].Mirrors != 2 || c.LookAlikes[1].Mirrors != 5 ||
			c.LookAlikes[1].Question.Stem != "Which two keep the image small?" {
			t.Fatalf("kept %+v", c.LookAlikes)
		}
		// A look-alike that fails the checks doesn't use up its miss.
		want := []string{ReasonNotMissed, ReasonSecondLookAlike, ReasonSameOptions}
		if got := dropReasons(c.Dropped); !reflect.DeepEqual(got, want) {
			t.Fatalf("dropped %v, want %v", got, want)
		}
		if c.Dropped[0].What != "question: Question 3 wasn't missed?" {
			t.Fatalf("What = %q", c.Dropped[0].What)
		}
	})

	t.Run("a look-alike has the miss's topic, subtopic and kind, and passes the paper's question checks", func(t *testing.T) {
		otherTopic := good("In another topic?")
		otherTopic.Topic, otherTopic.Subtopic = "kubernetes", "workloads"
		otherSubtopic := good("In another subtopic?")
		otherSubtopic.Subtopic = "images"
		single := good("Single-answer, for a Choose-N miss?")
		single.Subtopic = "images"
		multi := forImages("Pick all that apply, for a Choose-N miss?")
		multi.Kind = Multi
		threeOptions := good("Only three options?")
		threeOptions.Options = threeOptions.Options[:3]
		lowDifficulty := forImages("Difficulty 0?")
		lowDifficulty.Difficulty = 0
		for _, tc := range []struct {
			name string
			la   LookAlike
			want string
		}{
			{"another topic", likeOf(2, otherTopic), ReasonLookAlikeShape},
			{"another subtopic", likeOf(2, otherSubtopic), ReasonLookAlikeShape},
			{"another kind", likeOf(5, single), ReasonLookAlikeShape},
			{"a pick-all question", likeOf(5, multi), ReasonLookAlikeShape},
			{"the kind's shape", likeOf(2, threeOptions), ReasonSingle},
			{"the difficulty", likeOf(5, lowDifficulty), ReasonDifficulty},
			{"a stem already stored", likeOf(5, forImages("  An EXISTING   question? ")), ReasonDuplicate},
		} {
			c := ValidateDebrief(DebriefReply{LookAlikes: []LookAlike{tc.la}}, debriefAsk(true), known())
			if len(c.LookAlikes) != 0 || !reflect.DeepEqual(dropReasons(c.Dropped), []string{tc.want}) {
				t.Fatalf("%s: kept %d, dropped %v, want %q", tc.name, len(c.LookAlikes), dropReasons(c.Dropped), tc.want)
			}
		}
		k := known()
		c := ValidateDebrief(DebriefReply{LookAlikes: []LookAlike{likeOf(2, good("The same stem?")), likeOf(5, forImages("the  same STEM?"))}}, debriefAsk(true), k)
		if len(c.LookAlikes) != 1 || !reflect.DeepEqual(dropReasons(c.Dropped), []string{ReasonDuplicate}) {
			t.Fatalf("two look-alikes with one stem: kept %d, dropped %v", len(c.LookAlikes), dropReasons(c.Dropped))
		}
		if len(k.StemKeys["docker"]) != 1 {
			t.Fatal("ValidateDebrief must not modify Known")
		}
	})

	t.Run("tags survive as an existing m<id> or a key from this reply", func(t *testing.T) {
		q := good("Which compose setting waits for a healthy database?")
		q.Options[0].Mistake = "m12" // on the correct option: cleared
		q.Options[1].Mistake = "m12" // listed: kept
		q.Options[2].Mistake = "n1"  // this reply's mistake: kept
		q.Options[3].Mistake = "m99" // not listed: cleared
		q5 := forImages("Which two keep the image small?")
		q5.Options[2].Mistake = "n2" // a dropped mistake's key: cleared
		q5.Options[3].Mistake = "n7" // no such key: cleared
		q5.Options[4].Mistake = "n1"
		r := DebriefReply{
			NewMistakes: []ExamMistake{
				{Key: "n1", Question: 2, Belief: "depends_on waits until a service is ready", Correction: "only with condition: service_healthy"},
				{Key: "n2", Question: 3, Belief: "question 3 wasn't missed", Correction: "c"},
			},
			LookAlikes: []LookAlike{likeOf(2, q), likeOf(5, q5)},
		}
		c := ValidateDebrief(r, debriefAsk(false), known())
		if len(c.LookAlikes) != 2 || len(c.Mistakes) != 1 {
			t.Fatalf("kept %d look-alikes and %d mistakes; dropped %v", len(c.LookAlikes), len(c.Mistakes), dropReasons(c.Dropped))
		}
		if got, want := tagsOf(c.LookAlikes[0].Question), []string{"", "m12", "n1", ""}; !reflect.DeepEqual(got, want) {
			t.Fatalf("tags %v, want %v", got, want)
		}
		if got, want := tagsOf(c.LookAlikes[1].Question), []string{"", "", "", "", "n1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("tags %v, want %v", got, want)
		}
		if r.LookAlikes[0].Question.Options[0].Mistake != "m12" || r.LookAlikes[1].Question.Options[2].Mistake != "n2" {
			t.Fatal("the reply was modified")
		}
	})
}

func TestDebriefSchema(t *testing.T) {
	raw, err := DebriefSchema()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "$ref") {
		t.Fatal("the schema Claude gets must be self-contained")
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	req := toStrings(s["required"])
	sort.Strings(req)
	if want := []string{"debrief", "disputes", "look_alikes", "new_mistakes"}; !reflect.DeepEqual(req, want) {
		t.Fatalf("top-level required = %v, want %v", req, want)
	}
	props := s["properties"].(map[string]any)
	question := props["look_alikes"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["question"].(map[string]any)
	qprops := question["properties"].(map[string]any)
	if got := toStrings(qprops["kind"].(map[string]any)["enum"]); !reflect.DeepEqual(got, []string{"single", "choose"}) {
		t.Fatalf("look-alike kind enum = %v, want the paper kinds", got)
	}
	if got := toStrings(qprops["code_lang"].(map[string]any)["enum"]); !reflect.DeepEqual(got, CodeLangs) {
		t.Fatalf("code_lang enum = %v, want %v", got, CodeLangs)
	}
	walkObjects(t, s, "$")
}

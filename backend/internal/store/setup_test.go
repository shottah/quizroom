package store_test

import (
	"reflect"
	"strings"
	"testing"

	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

const setupCard = "You asked Claude to set up SAA-C03 from its official exam guide."

func setupRequest(topic, code string) store.JobRequest {
	return store.JobRequest{Kind: store.JobSetup, Setup: &store.SetupRequest{Code: code, Topic: topic, TopicName: "Docker", Asks: "the 2025 guide"}}
}

// failedSetupJob queues a setup job, runs it and fails it.
func failedSetupJob(t *testing.T, st *store.Store, topic, code string) int64 {
	t.Helper()
	id, err := st.CreateChatJob(ctx, setupCard, "request", setupRequest(topic, code))
	if err != nil {
		t.Fatal(err)
	}
	if j, _ := st.ClaimJob(ctx); j == nil || j.ID != id {
		t.Fatalf("claimed %+v, want job %d", j, id)
	}
	if err := st.FailJob(ctx, id, "Claude couldn't finish."); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPendingSetupJob(t *testing.T) {
	st := storetest.New(t)
	id, err := st.CreateChatJob(ctx, setupCard, "request", setupRequest("docker", "SAA-C03"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.PendingSetupJob(ctx, "docker", "saa-c03"); err != nil || got == nil || *got != id {
		t.Fatalf("got %v, %v; want job %d", got, err, id)
	}
	if got, err := st.PendingSetupJob(ctx, "kubernetes", "SAA-C03"); err != nil || got != nil {
		t.Fatalf("another topic's setup: %v, %v", got, err)
	}
	if err := st.FinishJob(ctx, id, store.JobResult{}, "Done."); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PendingSetupJob(ctx, "docker", "saa-c03"); err != nil || got != nil {
		t.Fatalf("a finished setup is still pending: %v, %v", got, err)
	}
}

func TestFinishJobThenQueuesAfterReply(t *testing.T) {
	st := storetest.New(t)
	id, err := st.CreateChatJob(ctx, "Set up SAA-C03", "message", store.JobRequest{Text: "Set up SAA-C03"})
	if err != nil {
		t.Fatal(err)
	}
	req := setupRequest("docker", "SAA-C03")
	nextID, err := st.FinishJobThen(ctx, id, store.JobResult{Reply: "On it."}, "On it.", &store.NextJob{Card: setupCard, Request: req})
	if err != nil || nextID == 0 {
		t.Fatalf("next job %d, %v", nextID, err)
	}
	hist, err := st.ChatHistory(ctx, 10)
	if err != nil || len(hist) != 3 {
		t.Fatalf("%v %+v", err, hist)
	}
	if hist[0].Role != "user" || hist[0].Text != "Set up SAA-C03" ||
		hist[1].Role != "assistant" || hist[1].Text != "On it." ||
		hist[2].Role != "user" || hist[2].Text != setupCard || hist[2].Kind != "request" ||
		hist[2].JobID == nil || *hist[2].JobID != nextID {
		t.Fatalf("history %+v", hist)
	}
	if j, err := st.Job(ctx, nextID); err != nil || j.Status != "queued" || !reflect.DeepEqual(j.Request, req) {
		t.Fatalf("%v %+v", err, j)
	}
	if j, err := st.Job(ctx, id); err != nil || j.Status != "done" {
		t.Fatalf("%v %+v", err, j)
	}

	// Without a next job it is FinishJob.
	other, err := st.CreateChatJob(ctx, "Hello", "message", store.JobRequest{Text: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := st.FinishJobThen(ctx, other, store.JobResult{}, "Hi.", nil); err != nil || n != 0 {
		t.Fatalf("got %d, %v", n, err)
	}
	if j, _ := st.Job(ctx, other); j.Status != "done" {
		t.Fatalf("%+v", j)
	}
	if after, _ := st.ChatHistory(ctx, 10); len(after) != 5 || after[4].Text != "Hi." {
		t.Fatalf("history %+v", after)
	}
}

// One setup job per exam: retrying a failed one while another is queued or
// running returns that one.
func TestRetrySetupReturnsPending(t *testing.T) {
	st := storetest.New(t)
	failed := failedSetupJob(t, st, "docker", "SAA-C03")

	// None pending: a new job with the same request and a Retrying card.
	again, err := st.RetryJob(ctx, failed)
	if err != nil || again == failed {
		t.Fatalf("retry gave job %d, %v", again, err)
	}
	j, _ := st.Job(ctx, again)
	if j.Status != "queued" || !reflect.DeepEqual(j.Request, setupRequest("docker", "SAA-C03")) {
		t.Fatalf("%+v", j)
	}
	hist, _ := st.ChatHistory(ctx, 1)
	if len(hist) != 1 || !strings.HasPrefix(hist[0].Text, "Retrying: ") {
		t.Fatalf("%+v", hist)
	}

	// Another is pending (code in another case): retry returns it.
	if err := st.FinishJob(ctx, again, store.JobResult{}, "Done."); err != nil {
		t.Fatal(err)
	}
	pending, err := st.CreateChatJob(ctx, setupCard, "request", setupRequest("docker", "saa-c03"))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := st.ChatHistory(ctx, 50)
	if got, err := st.RetryJob(ctx, failed); err != nil || got != pending {
		t.Fatalf("retry gave job %d, %v; want the pending setup %d", got, err, pending)
	}
	if after, _ := st.ChatHistory(ctx, 50); len(after) != len(before) {
		t.Fatalf("the retry added %d chat messages", len(after)-len(before))
	}
}

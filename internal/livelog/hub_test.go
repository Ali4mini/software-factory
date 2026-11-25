package livelog

import (
	"testing"
	"time"
)

func TestHubStreamAndSnapshot(t *testing.T) {
	hub := NewHub()
	hub.StartStep("run-1", "step-1", "build", "codex", "gpt-6.2-sol")

	snap, ch, unsub := hub.Subscribe("run-1", 0)
	defer unsub()

	if !snap.Active || snap.StepName != "build" || len(snap.Entries) != 1 {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}

	// Send partial JSONL line then complete it.
	hub.AppendChunk("run-1", "stdout", []byte(`{"type":"turn.`))
	select {
	case e := <-ch:
		t.Fatalf("did not expect partial line to be emitted yet, got %+v", e)
	case <-time.After(20 * time.Millisecond):
	}

	hub.AppendChunk("run-1", "stdout", []byte("started\"}\n"))
	select {
	case e := <-ch:
		if e.Stream != "stdout" || e.Text != `{"type":"turn.started"}` {
			t.Fatalf("unexpected entry: %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for streamed line")
	}

	// Partial trailing line flushed on FinishStep.
	hub.AppendChunk("run-1", "stderr", []byte("warning: trailing"))
	hub.FinishStep("run-1", 0)

	var got []Entry
	for i := 0; i < 2; i++ {
		select {
		case e := <-ch:
			got = append(got, e)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for finish entries")
		}
	}
	if got[0].Stream != "stderr" || got[0].Text != "warning: trailing" {
		t.Fatalf("expected flushed stderr line, got %+v", got[0])
	}
	if got[1].Stream != "system" {
		t.Fatalf("expected system finish line, got %+v", got[1])
	}

	after := hub.Snapshot("run-1", 2)
	if after.Active || after.ExitCode == nil || *after.ExitCode != 0 {
		t.Fatalf("unexpected finished snapshot: %+v", after)
	}
	if len(after.Entries) != 2 {
		t.Fatalf("expected 2 entries after seq 2, got %d", len(after.Entries))
	}
}

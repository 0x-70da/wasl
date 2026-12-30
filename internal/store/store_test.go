package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/0x-70da/wasl/internal/model"
)

func TestOpenPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Update(func(st *State) error {
		st.Intents["i1"] = &model.Intent{ID: "i1", Amount: 10007, Status: model.IntentStatusPending, CreatedAt: time.Now().UTC()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.state.Intents["i1"]; got == nil || got.Amount != 10007 {
		t.Fatalf("reloaded intent = %+v", got)
	}
}

func TestUpdateRollbackOnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("boom")
	if err := s.Update(func(st *State) error {
		st.Intents["bad"] = &model.Intent{ID: "bad"}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if err := s.View(func(st *State) error {
		if _, ok := st.Intents["bad"]; ok {
			t.Fatal("memory state was mutated after failed update")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.state.Intents["bad"]; ok {
		t.Fatal("disk state was mutated after failed update")
	}
}

func TestConcurrentUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("i%d", i)
			if err := s.Update(func(st *State) error {
				st.Intents[id] = &model.Intent{ID: id, Amount: int64(i + 1)}
				return nil
			}); err != nil {
				t.Errorf("update %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if err := s.View(func(st *State) error {
		if len(st.Intents) != n {
			t.Fatalf("intents = %d, want %d", len(st.Intents), n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.state.Intents) != n {
		t.Fatalf("persisted intents = %d, want %d", len(reloaded.state.Intents), n)
	}
}

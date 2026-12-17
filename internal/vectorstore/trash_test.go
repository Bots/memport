package vectorstore

import (
	"testing"
	"time"

	"github.com/Bots/memport/internal/embeddings"
)

func TestForgetGoesToTrashAndRestoresWithSameID(t *testing.T) {
	s, err := Open(t.TempDir()+"/vectors.db", embeddings.NewHashEmbedder())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, _ := s.Add("the build server has 64 GB of RAM", "web", "")
	s.Add("the staging box runs in Helsinki", "web", "")

	if ok, err := s.DeleteBy(id, `token "laptop"`); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	hits, _ := s.Search("build server RAM", 5, "")
	for _, h := range hits {
		if h.ID == id {
			t.Fatal("forgotten memory still found by search")
		}
	}
	trash, _ := s.Trash()
	if len(trash) != 1 || trash[0].ID != id || trash[0].DeletedBy != `token "laptop"` {
		t.Fatalf("trash: %+v", trash)
	}
	if ok, _ := s.Delete(id); ok {
		t.Fatal("forgetting twice reported success")
	}

	if ok, err := s.Restore(id, "web"); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	hits, _ = s.Search("build server RAM", 5, "")
	if len(hits) == 0 || hits[0].ID != id {
		t.Fatalf("restored memory not back with its id: %+v", hits)
	}
	if trash, _ := s.Trash(); len(trash) != 0 {
		t.Fatalf("trash not emptied: %+v", trash)
	}
	log, _ := s.ForgetLog(10)
	if len(log) != 2 || log[0].Action != "restored" || log[1].Action != "forgot" || log[1].By != `token "laptop"` {
		t.Fatalf("log: %+v", log)
	}
}

func TestTrashIsPurgedAfterTrashDays(t *testing.T) {
	s, err := Open(t.TempDir()+"/vectors.db", embeddings.NewHashEmbedder())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, _ := s.Add("old note", "web", "")
	s.Delete(id)
	if n, _ := s.PurgeTrash(time.Now().Add((TrashDays - 1) * 24 * time.Hour)); n != 0 {
		t.Fatal("purged too early")
	}
	if n, _ := s.PurgeTrash(time.Now().Add((TrashDays + 1) * 24 * time.Hour)); n != 1 {
		t.Fatal("not purged after TrashDays")
	}
	if ok, _ := s.Restore(id, ""); ok {
		t.Fatal("restored after purge")
	}
	log, _ := s.ForgetLog(10)
	if len(log) == 0 || log[0].Action != "purged" || log[0].Preview != "old note" {
		t.Fatalf("purge not logged: %+v", log)
	}
}

func TestForgetSourceTrashesAll(t *testing.T) {
	s, _ := Open(t.TempDir()+"/vectors.db", embeddings.NewHashEmbedder())
	defer s.Close()
	s.Add("one", "hook:a", "")
	s.Add("two", "hook:a", "")
	s.Add("three", "hook:b", "")
	if n, _ := s.DeleteSourceBy("hook:a", "web"); n != 2 {
		t.Fatalf("deleted %d", n)
	}
	if trash, _ := s.Trash(); len(trash) != 2 {
		t.Fatalf("trash %d", len(trash))
	}
	if c, _ := s.Count(); c != 1 {
		t.Fatalf("count %d", c)
	}
}

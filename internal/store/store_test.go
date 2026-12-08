package store

import "testing"

func backends(t *testing.T) map[string]Store {
	t.Helper()
	sq, err := OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sq.Close() })
	return map[string]Store{"memory": NewMemory(), "sqlite": sq}
}

func TestStoreContract(t *testing.T) {
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) {
			a, _ := s.NextID("c")
			b, _ := s.NextID("c")
			if a != 1 || b != 2 {
				t.Fatalf("ids = %d,%d", a, b)
			}
			for _, id := range []string{"b", "a", "c"} {
				if err := s.Put("c", id, Doc{"id": id}); err != nil {
					t.Fatal(err)
				}
			}
			// overwrite keeps position
			_ = s.Put("c", "b", Doc{"id": "b", "x": "y"})
			list, _ := s.List("c")
			if len(list) != 3 || list[0]["id"] != "b" || list[1]["id"] != "a" || list[0]["x"] != "y" {
				t.Fatalf("list = %v", list)
			}
			if _, ok, _ := s.Get("c", "zz"); ok {
				t.Fatal("unexpected hit")
			}
			if ok, _ := s.Delete("c", "a"); !ok {
				t.Fatal("delete failed")
			}
			if ok, _ := s.Delete("c", "a"); ok {
				t.Fatal("double delete")
			}
			if list, _ = s.List("c"); len(list) != 2 {
				t.Fatalf("after delete: %v", list)
			}
			_ = s.Reset()
			if list, _ = s.List("c"); len(list) != 0 {
				t.Fatal("reset left data")
			}
			if n, _ := s.NextID("c"); n != 1 {
				t.Fatalf("counter not reset: %d", n)
			}
		})
	}
}

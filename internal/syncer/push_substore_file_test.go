package syncer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPushSubStore_FileModeCreateAndPatch(t *testing.T) {
	var mu sync.Mutex
	files := make(map[string]map[string]any)
	var requests []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/secret/api/files":
			items := make([]map[string]any, 0, len(files))
			for _, f := range files {
				items = append(items, f)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   items,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/secret/api/files":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			name, _ := body["name"].(string)
			files[name] = body
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": body})
		case r.Method == http.MethodPatch && r.URL.Path == "/secret/api/file/my-loon-conf":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			existing, ok := files["my-loon-conf"]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			for k, v := range body {
				existing[k] = v
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": existing})
		default:
			// Must NEVER call GET /api/file/{missing} or /api/subs in file mode!
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "failed", "message": "unexpected path " + r.Method + " " + r.URL.Path})
		}
	}))
	defer srv.Close()

	cfg := PushTargetConfig{
		Type:         "sub_store",
		Format:       "loon",
		SubStoreURL:  srv.URL + "/secret/api/files", // also verifies suffix normalization
		SubStoreName: "my-loon-conf",
		SubStoreMode: "file",
	}

	// 1. First push creates new Sub-Store file via POST /api/files.
	res1 := PushToTarget(context.Background(), cfg, "[General]\n# v1\n", 4)
	if !res1.Success || res1.HTTPStatus != http.StatusCreated ||
		res1.RemoteURL != srv.URL+"/secret/api/file/my-loon-conf" ||
		!strings.Contains(res1.Message, "created Sub-Store file") {
		t.Fatalf("first file-mode push failed: %+v", res1)
	}

	mu.Lock()
	created := files["my-loon-conf"]
	mu.Unlock()
	if created["type"] != "file" || created["source"] != "local" || created["displayName"] != "my-loon-conf" {
		t.Fatalf("unexpected created Sub-Store file payload: %+v", created)
	}

	// 2. Second push updates existing file via PATCH /api/file/my-loon-conf preserving displayName.
	res2 := PushToTarget(context.Background(), cfg, "[General]\n# v2\n", 5)
	if !res2.Success || res2.HTTPStatus != http.StatusOK ||
		res2.RemoteURL != srv.URL+"/secret/api/file/my-loon-conf" ||
		!strings.Contains(res2.Message, "updated Sub-Store file") {
		t.Fatalf("second file-mode push failed: %+v", res2)
	}

	mu.Lock()
	updated := files["my-loon-conf"]
	gotReqs := append([]string(nil), requests...)
	mu.Unlock()
	if updated["content"] != "[General]\n# v2\n" || updated["displayName"] != "my-loon-conf" {
		t.Fatalf("unexpected updated Sub-Store file: %+v", updated)
	}
	wantReqs := []string{
		"GET /secret/api/files",
		"POST /secret/api/files",
		"GET /secret/api/files",
		"PATCH /secret/api/file/my-loon-conf",
	}
	if strings.Join(gotReqs, "|") != strings.Join(wantReqs, "|") {
		t.Fatalf("unexpected Sub-Store request sequence:\n got: %v\nwant: %v", gotReqs, wantReqs)
	}
}

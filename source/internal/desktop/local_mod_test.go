package desktop

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func localModTestRequest(t *testing.T, app *App, fields map[string]string, data []byte, csrf string, status int) localModView {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if data != nil {
		file, err := form.CreateFormFile("file", "Example.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+app.address+"/api/local-mod", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Origin", "http://"+app.address)
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s got %d, want %d (%s)", fields["action"], rec.Code, status, rec.Body)
	}
	var response localModView
	if status == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || !response.OK {
			t.Fatalf("unexpected local mod reply (%s): %v", rec.Body, err)
		}
	}
	return response
}

func localModTestZIP(t *testing.T, dll []byte, asset string) []byte {
	t.Helper()
	return makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"Example/Example.dll", dll, 0600},
		localArchiveTestMember{"Example/data", []byte(asset), 0600},
	)
}

package panel

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImportCockpitRejectsTooManyAccounts(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprint(part, "[")
	for i := 0; i < maxCockpitAccounts+1; i++ {
		if i > 0 {
			_, _ = fmt.Fprint(part, ",")
		}
		_, _ = fmt.Fprint(part, "{}")
	}
	_, _ = fmt.Fprint(part, "]")
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	(&Panel{}).importCockpit(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "too many accounts") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

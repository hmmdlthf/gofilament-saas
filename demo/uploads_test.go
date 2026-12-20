package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io/fs"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golaravel/golaravel/pkg/storage"
)

// TestMain removes the process's upload folder once the tests are done.
func TestMain(m *testing.M) {
	code := m.Run()
	if uploadsRoot != "" && strings.Contains(filepath.Base(uploadsRoot), "cloudly-demo-uploads-") {
		_ = os.RemoveAll(uploadsRoot)
	}
	os.Exit(code)
}

// uploadBrandLogo uploads a small PNG to Rae's brand screen and returns
// the upload's value and preview URL.
func uploadBrandLogo(t *testing.T, app *App) (string, string) {
	t.Helper()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, _ := w.CreateFormFile("file", "logo.png")
	_, _ = part.Write(img.Bytes())
	_ = w.Close()
	req := httptest.NewRequest("POST", "/reseller/api/resources/partner-brand/uploads?field=logo_file", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer demo-reseller")
	rec := serve(app, req)
	if rec.Code != 201 {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ Value, URL string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Value == "" || out.URL == "" {
		t.Fatalf("upload answer %s %v", rec.Body.String(), err)
	}
	return out.Value, out.URL
}

// files lists the regular files under dir ("" names when dir is missing).
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// A brand logo Rae uploads lands in the process's temporary folder, not
// the working directory; its link opens; saved, it is served too; and the
// next Build (the hourly reset) empties the folder.
func TestBrandUploadsStayInTheTemporaryFolder(t *testing.T) {
	cwdBefore := len(files(t, "storage"))
	app := mustBuild(t)
	if uploadsRoot == "" {
		t.Fatal("no upload folder was set up")
	}
	value, link := uploadBrandLogo(t, app)
	if got := len(files(t, "storage")); got != cwdBefore {
		t.Fatalf("the upload wrote under the working directory: %v", files(t, "storage"))
	}
	if len(files(t, uploadsRoot)) == 0 {
		t.Fatalf("nothing under %s", uploadsRoot)
	}
	if rec := serve(app, httptest.NewRequest("GET", link, nil)); rec.Code != 200 {
		t.Fatalf("GET %s = %d", link, rec.Code)
	}

	// saved on the brand, the logo has a public address that opens
	rae := partnerByEmail(t, app, "rae@stackshop.test")
	must(t, app, seatByKey("reseller"), "PUT", "/reseller/api/resources/partner-brand/"+rae.ID,
		map[string]any{"name": "StackShop", "logo_file": value})
	rae, err := app.Partners.Partner(context.Background(), rae.ID)
	if err != nil || rae.Brand == nil || rae.Brand.LogoPath == "" {
		t.Fatalf("brand after save: %+v %v", rae.Brand, err)
	}
	logo := storage.Disk(app.Partners.BrandDisk()).URL(rae.Brand.LogoPath)
	if rec := serve(app, httptest.NewRequest("GET", logo, nil)); rec.Code != 200 {
		t.Fatalf("GET %s = %d", logo, rec.Code)
	}
	if _, err := os.Stat(filepath.Join(uploadsRoot, "brand", rae.Brand.LogoPath)); err != nil {
		t.Fatalf("saved logo: %v", err)
	}

	// the reset wipes it
	again := mustBuild(t)
	if left := files(t, uploadsRoot); len(left) != 0 {
		t.Fatalf("left after the reset: %v", left)
	}
	if rec := serve(again, httptest.NewRequest("GET", logo, nil)); rec.Code != 404 {
		t.Fatalf("GET %s after the reset = %d", logo, rec.Code)
	}
}

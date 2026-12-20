package main

import (
	"log"
	"os"
	"path/filepath"
	"sync"

	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/router"
	"github.com/golaravel/golaravel/pkg/storage"
)

// Brand images that resellers and distributors upload (logo, dark logo,
// favicon) go to a temporary folder made once per process, never the
// working directory, and are wiped at every reset: nothing a visitor
// uploads outlives the hour. They sit on one public disk, linked directly
// so the logo shows; the sandbox caps each request at 1 MB, and the fields
// accept only images.
const (
	brandDisk    = "demo-brand"
	brandDiskURL = "/storage/demo-brand"
)

var (
	uploadsOnce sync.Once
	uploadsRoot string // the process's temporary folder; "" until set up
	uploadsErr  error
)

// setupUploads makes the temporary folder and registers the brand disk,
// once per process and before anything uses storage: golaravel's default
// disks read STORAGE_PATH on first use, so it is pointed into the folder
// too (unless set).
func setupUploads() error {
	uploadsOnce.Do(func() {
		root, err := os.MkdirTemp("", "cloudly-demo-uploads-")
		if err != nil {
			uploadsErr = err
			return
		}
		if os.Getenv("STORAGE_PATH") == "" {
			_ = os.Setenv("STORAGE_PATH", filepath.Join(root, "app"))
		}
		// no secret: the driver signs with a random per-process key, and
		// this disk's files are public anyway
		d, err := storage.NewLocalDriver(filepath.Join(root, "brand"), brandDiskURL)
		if err != nil {
			uploadsErr = err
			return
		}
		storage.RegisterDisk(brandDisk, d.SetVisibility(storage.VisibilityPublic))
		uploadsRoot = root
	})
	return uploadsErr
}

// resetUploads empties the brand disk (only folders under our own
// temporary root, never a STORAGE_PATH set from outside).
func resetUploads() {
	if uploadsRoot == "" {
		return
	}
	for _, dir := range []string{"brand", "app"} {
		p := filepath.Join(uploadsRoot, dir)
		if err := os.RemoveAll(p); err != nil {
			log.Printf("demo: clearing uploads: %v", err)
		}
		_ = os.MkdirAll(p, 0o755)
	}
}

// serveUploads serves the brand disk's files (GET and HEAD only: the
// signed upload links of golaravel's storage handler aren't mounted).
func serveUploads(r *router.Router) {
	h := storage.Handler()
	serve := func(c *gcontext.Context) error {
		h.ServeHTTP(&c.Response, c.Request)
		return nil
	}
	r.GET(brandDiskURL+"/*filepath", serve)
	r.HEAD(brandDiskURL+"/*filepath", serve)
}

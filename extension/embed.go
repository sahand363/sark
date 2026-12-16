// Package extension holds the sark Chrome extension (Manifest V3). The Go
// file only embeds it so the panel can serve it as a zip
// (Settings > Browser > Download the extension).
package extension

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"time"
)

//go:embed manifest.json background.js policy.js page-fns.js snapshot.js popup.html popup.js popup.css icons/*.png README.txt
var FS embed.FS

// Folder is the top folder inside the zip (the one to "Load unpacked").
const Folder = "sark-chrome-extension"

// Zip packs the extension into a zip with one top folder.
func Zip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mod := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC) // stable bytes for the same content
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: Folder + "/" + p, Method: zip.Deflate, Modified: mod})
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Version is the extension version in manifest.json.
func Version() string {
	b, err := FS.ReadFile("manifest.json")
	if err != nil {
		return ""
	}
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(b, &m)
	return m.Version
}

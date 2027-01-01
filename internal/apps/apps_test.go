package apps

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadIcon(t *testing.T) {
	icns := []byte("icns\x00\x00\x00\x00")
	for _, size := range []int{32, 128, 512} {
		var b bytes.Buffer
		png.Encode(&b, image.NewGray(image.Rect(0, 0, size, size)))
		icns = append(icns, "ic07"...)
		icns = binary.BigEndian.AppendUint32(icns, uint32(b.Len()+8))
		icns = append(icns, b.Bytes()...)
	}
	p := filepath.Join(t.TempDir(), "x.icns")
	os.WriteFile(p, icns, 0o600)
	if img, err := LoadIcon(p); err != nil || img.Bounds().Dx() != 128 {
		t.Errorf("%v", err)
	}
	os.WriteFile(p, []byte("icns\x00\x00\x00\x00ic07\xff\xff\xff\xff"), 0o600)
	if _, err := LoadIcon(p); err == nil {
		t.Error("accepted a broken file")
	}
}

func TestInstalled(t *testing.T) {
	list := Installed()
	t.Logf("%d apps", len(list))
	for _, a := range list {
		if a.Name == "" || a.Rule == "" || len(a.Exec) == 0 {
			t.Errorf("incomplete: %+v", a)
		}
	}
	if a, ok := Find([]App{{Name: "Firefox", Rule: "firefox"}}, "/usr/lib/firefox/firefox"); !ok || a.Name != "Firefox" {
		t.Error("did not find the app of an executable")
	}
}

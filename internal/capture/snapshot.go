package capture

import (
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

func (f *Frame) Save(path string) error {
	img, err := f.RGBA(nil)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if strings.ToLower(filepath.Ext(path)) == ".png" {
		err = png.Encode(file, img)
	} else {
		err = jpeg.Encode(file, img, &jpeg.Options{Quality: 95})
	}
	closeErr := file.Close()
	if err != nil {
		os.Remove(path)
		return err
	}
	return closeErr
}

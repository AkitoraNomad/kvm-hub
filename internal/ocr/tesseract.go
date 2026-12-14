// Package ocr implements interchangeable local providers for vision.
package ocr

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/draw"
	"kvm-hub/internal/vision"
)

type Tesseract struct{ Language string }

func Detect(language string) Tesseract {
	if language != "auto" && language != "" {
		return Tesseract{language}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, _ := exec.CommandContext(ctx, "tesseract", "--list-langs").Output()
	available := strings.Fields(string(raw))
	var enabled []string
	for _, l := range []string{"chi_sim", "eng"} {
		for _, word := range available {
			if word == l {
				enabled = append(enabled, l)
				break
			}
		}
	}
	return Tesseract{strings.Join(enabled, "+")}
}
func (t Tesseract) Name() string {
	if t.Language == "" {
		return "unavailable"
	}
	return "tesseract/" + t.Language
}
func (t Tesseract) Recognize(ctx context.Context, gray *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return t.recognize(ctx, gray, r, "11")
}
func (t Tesseract) RecognizeBlock(ctx context.Context, gray *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return t.recognize(ctx, gray, r, "6")
}
func (t Tesseract) recognize(ctx context.Context, gray *image.Gray, r image.Rectangle, psm string) ([]vision.Element, error) {
	if r.Empty() || !r.In(gray.Bounds()) {
		return nil, errors.New("invalid Tesseract region")
	}
	if t.Language == "" {
		return nil, errors.New("OCR unavailable: install Tesseract and chi_sim or eng data")
	}
	scale := 1
	if r.Dx()*r.Dy() <= 120000 {
		scale = 4
	} else if r.Dx()*r.Dy() <= 750000 {
		scale = 2
	}
	// A synthetic border keeps tight crops legible without reading outside
	// the authorized ROI. Remove it when projecting TSV boxes back.
	const pad = 10
	img := prepare(gray, r, scale, pad, psm == "6")
	w, h := img.Rect.Dx(), img.Rect.Dy()
	header := fmt.Sprintf("P5\n%d %d\n255\n", w, h)
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tesseract", "stdin", "stdout", "-l", t.Language, "--psm", psm, "tsv")
	cmd.Env = append(os.Environ(), "OMP_THREAD_LIMIT=2")
	cmd.Stdin = bytes.NewReader(append([]byte(header), img.Pix...))
	raw, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("Tesseract failed (%s), check executable and language packs", t.Language)
	}
	return lines(raw, r, scale, pad), nil
}

func prepare(gray *image.Gray, r image.Rectangle, scale, pad int, block bool) *image.Gray {
	src := gray.SubImage(r).(*image.Gray)
	var hist [256]int
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := src.PixOffset(r.Min.X, y)
		for _, p := range src.Pix[i : i+r.Dx()] {
			hist[p]++
		}
	}
	mid := r.Dx() * r.Dy() / 2
	bg := 0
	for mid >= hist[bg] {
		mid -= hist[bg]
		bg++
	}
	img := image.NewGray(image.Rect(0, 0, r.Dx()*scale+2*pad, r.Dy()*scale+2*pad))
	draw.Draw(img, img.Rect, image.NewUniform(color.Gray{Y: uint8(bg)}), image.Point{}, draw.Src)
	if scale > 1 {
		draw.BiLinear.Scale(img, img.Rect.Inset(pad), src, r, draw.Src, nil)
	} else {
		draw.Draw(img, img.Rect.Inset(pad), src, r.Min, draw.Src)
	}
	if block && bg < 128 {
		for i, p := range img.Pix {
			img.Pix[i] = 255 - p
		}
	}
	return img
}

// Group TSV words by block, paragraph and line. Elements are OCR text
// regions, never assertions about which OS widgets are actionable.
func lines(data []byte, r image.Rectangle, scale, pad int) []vision.Element {
	var out []vision.Element
	var key string
	var bounds image.Rectangle
	var text strings.Builder
	var conf float64
	count := 0
	flush := func() {
		if count == 0 {
			return
		}
		bounds = bounds.Sub(image.Pt(pad, pad)).Intersect(image.Rect(0, 0, r.Dx()*scale, r.Dy()*scale))
		b := image.Rect(bounds.Min.X/scale, bounds.Min.Y/scale, (bounds.Max.X+scale-1)/scale, (bounds.Max.Y+scale-1)/scale).Add(r.Min).Intersect(r)
		if !b.Empty() {
			out = append(out, vision.Element{Kind: "text", Text: text.String(), Bounds: vision.Box{b.Min.X, b.Min.Y, b.Max.X, b.Max.Y}, Confidence: conf / (100 * float64(count))})
		}
		text.Reset()
		count = 0
		conf = 0
		bounds = image.Rectangle{}
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), "\t", 12)
		if len(f) != 12 || f[0] != "5" || strings.TrimSpace(f[11]) == "" {
			continue
		}
		score, e := strconv.ParseFloat(f[10], 64)
		if e != nil || !(score >= 0 && score <= 100) {
			continue
		}
		var a [4]int
		for i := range a {
			a[i], e = strconv.Atoi(f[6+i])
			if e != nil {
				break
			}
		}
		if e != nil || a[2] <= 0 || a[3] <= 0 {
			continue
		}
		k := strings.Join(f[1:5], "/")
		if k != key {
			flush()
			key = k
		}
		prev, _ := utf8.DecodeLastRuneInString(text.String())
		next, _ := utf8.DecodeRuneInString(f[11])
		if text.Len() > 0 && a[0]-bounds.Max.X > max(1, a[3]/5) && !(unicode.Is(unicode.Han, prev) && unicode.Is(unicode.Han, next)) {
			text.WriteByte(' ')
		}
		text.WriteString(f[11])
		bounds = bounds.Union(image.Rect(a[0], a[1], a[0]+a[2], a[1]+a[3]))
		count++
		conf += score
	}
	flush()
	return out
}

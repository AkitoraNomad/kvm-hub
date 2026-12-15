// Package scripts holds trusted adapters shipped with the application.
package scripts

import _ "embed"

//go:embed console_ocr.py
var consoleOCR string

//go:embed ppocr_worker.py
var ppocrWorker string

// Python -I -c cannot import sibling files. Supply the same raster reader
// as the standalone worker without adding a directory to the import path.
var PPOCR = consoleOCR + "\n" + ppocrWorker

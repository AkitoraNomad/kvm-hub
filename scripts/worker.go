// Package scripts holds trusted adapters shipped with the application.
package scripts

import (
	_ "embed"
	"strconv"
)

//go:embed console_ocr.py
var consoleOCR string

//go:embed ppocr_worker.py
var ppocrWorker string

// Register the bundled module in its own namespace. The isolated Python
// launcher can use normal imports without searching the working directory.
var PPOCR = "import sys, types\n" +
	"sys.modules['console_ocr'] = types.ModuleType('console_ocr')\n" +
	"exec(" + strconv.Quote(consoleOCR) + ", vars(sys.modules['console_ocr']))\n" + ppocrWorker

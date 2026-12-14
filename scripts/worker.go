// Package scripts holds trusted adapters shipped with the application.
package scripts

import _ "embed"

//go:embed ppocr_worker.py
var PPOCR string

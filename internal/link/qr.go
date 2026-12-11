package link

import (
	"strings"

	"rsc.io/qr"
)

// QR is a pairing QR code, drawn for a terminal or as an image.
type QR struct{ code *qr.Code }

// NewQR encodes a payload from `wacli auth`. Level L keeps it as small as
// possible: a screen does not get scratched.
func NewQR(payload string) (*QR, error) {
	c, err := qr.Encode(payload, qr.L)
	if err != nil {
		return nil, err
	}
	return &QR{code: c}, nil
}

// Size is the number of modules on a side.
func (q *QR) Size() int { return q.code.Size }

// Dark reports whether the module at (x, y) is dark; outside the code, it
// is not.
func (q *QR) Dark(x, y int) bool { return q.code.Black(x, y) }

// Cells is the room Lines takes in a terminal: columns and rows.
func (q *QR) Cells(quiet int) (cols, rows int) {
	n := q.code.Size + 2*quiet
	return n, (n + 1) / 2
}

// Black on white in 256 colours, whatever the terminal's theme: phones read
// dark modules on a light background.
const (
	qrInk   = "\x1b[38;5;16;48;5;231m"
	qrReset = "\x1b[0m"
)

// Lines draws the code with half blocks, one module across and two down per
// character cell, so modules come out square, with a light margin of quiet
// modules around it.
func (q *QR) Lines(quiet int) []string {
	n := q.code.Size + 2*quiet
	dark := func(x, y int) bool { return y < n && q.code.Black(x-quiet, y-quiet) }
	out := make([]string, 0, (n+1)/2)
	for y := 0; y < n; y += 2 {
		var b strings.Builder
		b.WriteString(qrInk)
		for x := 0; x < n; x++ {
			switch top, bottom := dark(x, y), dark(x, y+1); {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString(qrReset)
		out = append(out, b.String())
	}
	return out
}

// PNG is the code as a grayscale image with the standard four-module margin,
// scale pixels per module, for a picture viewer.
func (q *QR) PNG(scale int) []byte {
	c := *q.code
	c.Scale = scale
	return c.PNG()
}

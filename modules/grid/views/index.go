// Package views holds the templates of the grid module.
package views

import (
	"strconv"

	_ "github.com/fletchhq/billioncheckboxes/ui/layouts"
)

// Index is the grid page. Its template is index.crest.
type Index struct {
	Checked int64
}

// CheckedText is the checked count with thousands separators.
func (i Index) CheckedText() string { return thousands(i.Checked) }

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	var b []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b = append(b, ',')
		}
		b = append(b, c)
	}
	return string(b)
}

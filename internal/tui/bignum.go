package tui

import "strings"

// Terminals have one text size, so the selected total is drawn with block
// characters: 5 pixels high, two pixels per line, 3 lines tall.
var glyphs = map[rune][5]string{
	'0': {"####", "#  #", "#  #", "#  #", "####"},
	'1': {" ## ", "  # ", "  # ", "  # ", " ###"},
	'2': {"####", "   #", "####", "#   ", "####"},
	'3': {"####", "   #", " ###", "   #", "####"},
	'4': {"#  #", "#  #", "####", "   #", "   #"},
	'5': {"####", "#   ", "####", "   #", "####"},
	'6': {"####", "#   ", "####", "#  #", "####"},
	'7': {"####", "   #", "  # ", " #  ", " #  "},
	'8': {"####", "#  #", "####", "#  #", "####"},
	'9': {"####", "#  #", "####", "   #", "####"},
	'.': {" ", " ", " ", " ", "#"},
	' ': {" ", " ", " ", " ", " "},
	'K': {"#  #", "# # ", "##  ", "# # ", "#  #"},
	'M': {"#   #", "## ##", "# # #", "#   #", "#   #"},
	'G': {"####", "#   ", "# ##", "#  #", "####"},
	'T': {"#####", "  #  ", "  #  ", "  #  ", "  #  "},
	'B': {"### ", "#  #", "### ", "#  #", "### "},
}

// bigText renders s ("191 GB") as three lines of equal width.
func bigText(s string) [3]string {
	var out [3]string
	for _, r := range s {
		g, ok := glyphs[r]
		if !ok {
			continue
		}
		for line := 0; line < 3; line++ {
			top := g[line*2]
			bottom := strings.Repeat(" ", len(top))
			if line*2+1 < 5 {
				bottom = g[line*2+1]
			}
			var b strings.Builder
			for i := range top {
				switch {
				case top[i] == '#' && bottom[i] == '#':
					b.WriteRune('█')
				case top[i] == '#':
					b.WriteRune('▀')
				case bottom[i] == '#':
					b.WriteRune('▄')
				default:
					b.WriteRune(' ')
				}
			}
			out[line] += b.String() + " "
		}
	}
	return out
}

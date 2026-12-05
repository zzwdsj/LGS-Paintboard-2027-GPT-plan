package pb

// SizeStep is one row of the fixed size ladder: once the active token count
// reaches Tokens, the picture is drawn with a longer side of Side pixels.
type SizeStep struct {
	Tokens int
	Side   int
}

// sizeSteps maps the number of active tokens to the rendered longer side in
// pixels. Automatic sizing snaps to these fixed steps instead of solving for a
// continuous scale, so the picture only takes a handful of known sizes.
var sizeSteps = []SizeStep{
	{0, 56},
	{60, 64},
	{120, 80},
	{240, 100},
	{480, 120},
	{1000, 150},
	{1800, 175},
	{2800, 200},
}

// SideForTokens picks the size step for n active tokens. The top step is capped
// at 200 px, so a large pool never makes the picture cover a big part of the
// board.
func SideForTokens(n int) int {
	side := sizeSteps[0].Side
	for _, s := range sizeSteps {
		if n >= s.Tokens {
			side = s.Side
		}
	}
	return side
}

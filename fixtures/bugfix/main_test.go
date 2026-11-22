package bugfix

import "testing"

func TestSum(t *testing.T) {
	cases := []struct{ a, b, want int }{
		{1, 2, 3},
		{0, 0, 0},
		{-1, 1, 0},
		{100, 200, 300},
	}
	for _, c := range cases {
		if got := Sum(c.a, c.b); got != c.want {
			t.Fatalf("Sum(%d,%d)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

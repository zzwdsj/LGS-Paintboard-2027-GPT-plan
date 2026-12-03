// Temporary probe: read the public board snapshot and compare it with the logo.
package main

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"time"

	"github.com/gorilla/websocket"

	"paintboard/internal/pb"
)

func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		panic(err)
	}
	b := img.Bounds()
	scale := 1
	iw, ih := b.Dx()*scale, b.Dy()*scale
	xOff, yOff := (1000-iw)/2, (600-ih)/2
	want := map[int]uint32{}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a < 0x8000 {
				continue
			}
			idx := (yOff+y)*1000 + xOff + x
			want[idx] = pb.RGBA(uint8(r>>8), uint8(g>>8), uint8(bl>>8))
		}
	}

	d := websocket.Dialer{HandshakeTimeout: 20 * time.Second, Proxy: http.ProxyFromEnvironment}
	conn, _, err := d.Dial("wss://pb.ika.zip/ws?public=1", nil)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			panic(err)
		}
		p, err := pb.Decompress(data)
		if err != nil {
			continue
		}
		if len(p) == 0 || p[0] != pb.MsgSnapshot {
			continue
		}
		s, err := pb.ParseSnapshot(p)
		if err != nil {
			panic(err)
		}
		fmt.Printf("snapshot %dx%d v%d colors=%d\n", s.W, s.H, s.Version, len(s.Colors))
		ok, bad := 0, 0
		shown := 0
		for idx, w := range want {
			got := s.Colors[idx]
			if got == w {
				ok++
				continue
			}
			bad++
			if shown < 8 {
				fmt.Printf("wrong idx %d want %#08x got %#08x\n", idx, w, got)
				shown++
			}
		}
		fmt.Printf("logo pixels=%d correct=%d wrong=%d (row-major)\n", len(want), ok, bad)
		// Alternative: snapshot stored column-major (idx = x*H + y).
		okC, badC := 0, 0
		for idx, w := range want {
			x, y := idx%1000, idx/1000
			cidx := x*600 + y
			if s.Colors[cidx] == w {
				okC++
			} else {
				badC++
			}
		}
		fmt.Printf("logo pixels=%d correct=%d wrong=%d (column-major)\n", len(want), okC, badC)
		blue := 0
		for _, c := range s.Colors {
			if c == 0xff0e90d2 {
				blue++
			}
		}
		fmt.Printf("blue pixels on board=%d\n", blue)
		white, minX, minY, maxX, maxY := 0, 1000, 600, -1, -1
		for i, c := range s.Colors {
			if c != 0xffffffff {
				continue
			}
			white++
			x, y := i%1000, i/1000
			if x < minX {
				minX = x
			}
			if y < minY {
				minY = y
			}
			if x > maxX {
				maxX = x
			}
			if y > maxY {
				maxY = y
			}
		}
		fmt.Printf("white pixels=%d bbox=(%d,%d)-(%d,%d)\n", white, minX, minY, maxX, maxY)
		wRow, wCol := 0, 0
		for i, c := range s.Colors {
			if c != 0xffffffff {
				continue
			}
			xr, yr := i%1000, i/1000
			if xr >= 410 && xr < 590 && yr >= 210 && yr < 390 {
				wRow++
			}
			xc, yc := i/600, i%600
			if xc >= 410 && xc < 590 && yc >= 210 && yc < 390 {
				wCol++
			}
		}
		fmt.Printf("white in logo box: row-major=%d column-major=%d\n", wRow, wCol)

		// Watch the public stream for 25s and count who changes the logo area.
		type change struct{ idx uint32; col uint32 }
		var changes []change
		deadline := time.Now().Add(8 * time.Second)
		conn.SetReadDeadline(deadline)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				break
			}
			q, err := pb.Decompress(data)
			if err != nil || len(q) == 0 || q[0] != pb.MsgPublic {
				continue
			}
			pub, err := pb.ParsePublic(q)
			if err != nil {
				continue
			}
			ds, db, colorAt := 0, 0, 0
			for seg := range pub.SegTick {
				var key uint32
				for j := uint32(0); j < pub.SegN[seg]; j++ {
					d := uint32(pub.DSmall[ds])
					ds++
					if d == 255 {
						d = pub.DBig[db]
						db++
					}
					key += d
					var idx uint32
					if pub.Order == 0 {
						idx = key
					} else {
						idx = (key%600)*1000 + key/600
					}
					if colorAt < len(pub.Colors) {
						changes = append(changes, change{idx, pub.Colors[colorAt]})
						colorAt++
					}
				}
			}
		}
		inLogo, whiteIn, otherIn := 0, 0, 0
		cols := map[uint32]int{}
		for _, ch := range changes {
			x, y := int(ch.idx)%1000, int(ch.idx)/1000
			if x >= 410 && x < 590 && y >= 210 && y < 390 {
				inLogo++
				if ch.col == 0xffffffff {
					whiteIn++
				} else if ch.col > 2 {
					otherIn++
					cols[ch.col]++
				}
			}
		}
		fmt.Printf("public changes in 25s=%d logo-area=%d white=%d other=%d\n", len(changes), inLogo, whiteIn, otherIn)
		for c, n := range cols {
			fmt.Printf("  other colour %#08x x%d\n", c, n)
		}
		for _, idx := range []int{362530, 361530} {
			fmt.Printf("pixel %d = %#08x\n", idx, s.Colors[idx])
		}
		return
	}
}

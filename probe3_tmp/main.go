// Temporary probe: watch recent public increments after a known version.
package main

import (
	"fmt"
	"time"

	"github.com/gorilla/websocket"

	"paintboard/internal/pb"
)

func snapshot(d *websocket.Dialer) *pb.Snapshot {
	conn, _, err := d.Dial("wss://pb.ika.zip/ws?public=1", nil)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			panic(err)
		}
		p, err := pb.Decompress(data)
		if err != nil || len(p) == 0 || p[0] != pb.MsgSnapshot {
			continue
		}
		s, err := pb.ParseSnapshot(p)
		if err != nil {
			panic(err)
		}
		return s
	}
}

func main() {
	d := &websocket.Dialer{HandshakeTimeout: 20 * time.Second}
	s := snapshot(d)
	fmt.Printf("snapshot v%d\n", s.Version)

	conn, _, err := d.Dial(fmt.Sprintf("wss://pb.ika.zip/ws?public=1&since=%d", s.Version), nil)
	if err != nil {
		panic(err)
	}
	defer conn.Close()

	inLogo, whiteIn, otherIn, total := 0, 0, 0, 0
	cols := map[uint32]int{}
	deadline := time.Now().Add(30 * time.Second)
	conn.SetReadDeadline(deadline)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		p, err := pb.Decompress(data)
		if err != nil || len(p) == 0 || p[0] != pb.MsgPublic {
			continue
		}
		pub, err := pb.ParsePublic(p)
		if err != nil {
			continue
		}
		ds, db, colorAt := 0, 0, 0
		for seg := range pub.SegTick {
			var key uint32
			for j := uint32(0); j < pub.SegN[seg]; j++ {
				dd := uint32(pub.DSmall[ds])
				ds++
				if dd == 255 {
					dd = pub.DBig[db]
					db++
				}
				key += dd
				var idx uint32
				if pub.Order == 0 {
					idx = key
				} else {
					idx = (key%600)*1000 + key/600
				}
				if colorAt >= len(pub.Colors) {
					continue
				}
				c := pub.Colors[colorAt]
				colorAt++
				total++
				x, y := int(idx)%1000, int(idx)/1000
				if x >= 410 && x < 590 && y >= 210 && y < 390 {
					inLogo++
					if c == 0xffffffff {
						whiteIn++
					} else if c > 2 {
						otherIn++
						cols[c]++
					}
				}
			}
		}
	}
	fmt.Printf("public since v: total=%d logo=%d white=%d other=%d\n", total, inLogo, whiteIn, otherIn)
	n := 0
	for c, k := range cols {
		fmt.Printf("  colour %#08x x%d\n", c, k)
		if n++; n >= 8 {
			break
		}
	}
}

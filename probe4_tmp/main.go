// Temporary probe: measure board churn between two delayed public snapshots.
package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"paintboard/internal/pb"
)

func snap() *pb.Snapshot {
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
	a := snap()
	fmt.Printf("A v%d\n", a.Version)
	time.Sleep(45 * time.Second)
	b := snap()
	fmt.Printf("B v%d\n", b.Version)
	changed, toWhite, fromWhite, logoChanged, logoWhite := 0, 0, 0, 0, 0
	for i := range a.Colors {
		x, y := i%1000, i/1000
		inLogo := x >= 410 && x < 590 && y >= 210 && y < 390
		if a.Colors[i] != b.Colors[i] {
			changed++
			if b.Colors[i] == 0xFFFFFFFF {
				toWhite++
			}
			if a.Colors[i] == 0xFFFFFFFF {
				fromWhite++
			}
			if inLogo {
				logoChanged++
			}
		}
		if inLogo && b.Colors[i] == 0xFFFFFFFF {
			logoWhite++
		}
	}
	wA, wB := 0, 0
	for i := range a.Colors {
		if a.Colors[i] == 0xFFFFFFFF {
			wA++
		}
		if b.Colors[i] == 0xFFFFFFFF {
			wB++
		}
	}
	fmt.Printf("changed=%d logoChanged=%d toWhite=%d fromWhite=%d whiteA=%d whiteB=%d logoWhite=%d\n",
		changed, logoChanged, toWhite, fromWhite, wA, wB, logoWhite)
}

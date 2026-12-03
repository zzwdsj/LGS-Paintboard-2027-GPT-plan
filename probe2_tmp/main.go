// Temporary probe: bind a fresh token, paint one magenta pixel at a known
// index, then locate where that colour landed on the board.
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"paintboard/internal/pb"
)

func main() {
	uid := 700000000 + int(time.Now().UnixNano()%200000000)
	body, _ := json.Marshal(map[string]int{"uid": uid})
	req, _ := http.NewRequest("POST", "https://pb.ika.zip/api/paint-token", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	fmt.Printf("claim %d %s\n", resp.StatusCode, string(raw))
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		panic(err)
	}
	tokStr, _ := m["paint_token"].(string)
	if tokStr == "" {
		tokStr, _ = m["token"].(string)
	}
	tokStr = strings.ReplaceAll(tokStr, "-", "")
	tokBytes, err := hex.DecodeString(tokStr)
	if err != nil || len(tokBytes) != 16 {
		fmt.Printf("bad token %q err=%v keys=%v\n", tokStr, err, m)
		os.Exit(1)
	}
	var tok [16]byte
	copy(tok[:], tokBytes)

	const idx = 123456
	magenta := pb.RGBA(255, 0, 255)

	d := websocket.Dialer{HandshakeTimeout: 20 * time.Second}
	conn, _, err := d.Dial("wss://pb.ika.zip/ws?public=1", nil)
	if err != nil {
		panic(err)
	}
	defer conn.Close()

	send := func(payload []byte) {
		if err := conn.WriteMessage(websocket.BinaryMessage, payload); err != nil {
			panic(err)
		}
	}
	readFor := func(d time.Duration) {
		conn.SetReadDeadline(time.Now().Add(d))
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				fmt.Printf("read end: %v\n", err)
				return
			}
			p, err := pb.Decompress(data)
			if err != nil {
				fmt.Printf("decompress: %v\n", err)
				continue
			}
			fmt.Printf("msg type %d len %d\n", p[0], len(p))
			switch p[0] {
			case pb.MsgTick:
				t, err := pb.ParseTick(p)
				if err == nil {
					for _, r := range t.Results {
						fmt.Printf("tick %d result %s value=%d\n", t.TickNo, pb.StatusName(r.Status), r.Value)
					}
				} else {
					fmt.Printf("parse tick: %v\n", err)
				}
			case pb.MsgSnapshot:
				s, err := pb.ParseSnapshot(p)
				if err == nil {
					fmt.Printf("snapshot in main conn v%d\n", s.Version)
				}
			}
		}
	}

	send(pb.EncodeBatch([]pb.Bind{{Slot: 0, Token: tok}}, nil))
	time.Sleep(1 * time.Second)
	fmt.Printf("paint idx=%d colour=%#08x\n", idx, magenta)
	send(pb.EncodeBatch(nil, []pb.Paint{{Slot: 0, Idx: idx, Color: magenta}}))
	readFor(6 * time.Second)
	fmt.Println("waiting 72s for the public snapshot to catch up")
	time.Sleep(72 * time.Second)

	// Fresh public connection: authoritative snapshot.
	conn2, _, err := d.Dial("wss://pb.ika.zip/ws?public=1", nil)
	if err != nil {
		panic(err)
	}
	defer conn2.Close()
	conn2.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, data, err := conn2.ReadMessage()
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
		fmt.Printf("snapshot v%d\n", s.Version)
		hits := 0
		for i, c := range s.Colors {
			if c == magenta {
				hits++
				if hits <= 10 {
					fmt.Printf("magenta at idx %d -> (%d,%d)\n", i, i%1000, i/1000)
				}
			}
		}
		fmt.Printf("magenta total=%d\n", hits)
		fmt.Printf("colour at idx %d = %#08x\n", idx, s.Colors[idx])
		x, y := idx/600, idx%600
		fmt.Printf("column-major candidate idx %d (x=%d,y=%d) = %#08x\n", y*1000+x, x, y, s.Colors[y*1000+x])
		return
	}
}

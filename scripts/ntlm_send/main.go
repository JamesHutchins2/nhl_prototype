// Command ntlm_send is the Go version of test_send.py: one POST to Ubiq's
// liveSafety with NTLM auth (not Basic), printing every step of the NTLM
// handshake and the final status and body.
//
// The password is read from UBIQ_API_PASSWORD (the environment or ./.env),
// never written in the code.
//
//	go run ./scripts/ntlm_send -event 317121           # Go's default (HTTP/2 when offered)
//	go run ./scripts/ntlm_send -event 317121 -http1    # force HTTP/1.1, like Python requests
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Azure/go-ntlmssp"
)

const url = "https://api.ubiqanalytics.com/liveSafety"

type payload struct {
	EventID int64  `json:"eventId"`
	Safe    bool   `json:"safe"`
	SentBy  string `json:"sentBy"`
	SentAt  string `json:"sentAt"`
}

// loadEnv sets variables from a .env file without overriding ones already set.
func loadEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		k = strings.TrimSpace(k)
		if os.Getenv(k) == "" {
			os.Setenv(k, strings.Trim(strings.TrimSpace(v), `'"`))
		}
	}
}

// trace prints each request the NTLM handshake makes and what came back.
type trace struct{ rt http.RoundTripper }

func (t trace) RoundTrip(req *http.Request) (*http.Response, error) {
	scheme, _, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	if scheme == "" {
		scheme = "(none)"
	}
	resp, err := t.rt.RoundTrip(req)
	if err != nil {
		fmt.Printf("  step: auth=%-9s --> error %v\n", scheme, err)
		return nil, err
	}
	var offers []string
	for _, h := range resp.Header.Values("WWW-Authenticate") {
		s, tok, _ := strings.Cut(h, " ")
		if tok != "" {
			s += " <challenge>"
		}
		offers = append(offers, s)
	}
	fmt.Printf("  step: auth=%-9s --> %s %d  server offers %v\n", scheme, resp.Proto, resp.StatusCode, offers)
	return resp, nil
}

func main() {
	event := flag.Int64("event", 319534, "Ubiq event id")
	safe := flag.Bool("safe", true, "safe value to send")
	sentBy := flag.String("sentby", "scott", "sentBy value")
	user := flag.String("user", "quant", "NTLM username (DOMAIN\\user also works)")
	http1 := flag.Bool("http1", false, "force HTTP/1.1 (Python requests always uses it)")
	flag.Parse()

	loadEnv(".env")
	password := os.Getenv("UBIQ_API_PASSWORD")
	if password == "" {
		log.Fatal("UBIQ_API_PASSWORD not set (environment or .env)")
	}

	body, _ := json.Marshal(payload{EventID: *event, Safe: *safe, SentBy: *sentBy,
		SentAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")})

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(*user, password) // carries the credentials; the Negotiator turns them into NTLM

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if *http1 {
		// HTTP/1.1 only: offer just http/1.1 in the TLS handshake and switch off HTTP/2.
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{NextProtos: []string{"http/1.1"}},
			TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{}}
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: ntlmssp.Negotiator{RoundTripper: trace{tr}}}

	fmt.Printf("POST %s  (http1=%t)\n%s\n", url, *http1, body)
	resp, err := client.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	fmt.Println("RESULT:", resp.StatusCode, string(text))
}

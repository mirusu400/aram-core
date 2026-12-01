package runtime

import (
	"slices"
	"testing"
)

type testHTTPRoutes struct {
	match    func(string) bool
	exchange func(string, string, []HTTPProperty, []byte) (int32, []HTTPProperty, []byte)
}

func (r testHTTPRoutes) Matches(rawURL string) bool { return r.match(rawURL) }
func (r testHTTPRoutes) Exchange(method, rawURL string, headers []HTTPProperty, body []byte) (int32, []HTTPProperty, []byte) {
	return r.exchange(method, rawURL, headers, body)
}

func TestHTTPRouteRecordPlaybackAndPrecedence(t *testing.T) {
	const routed = "https://archive.invalid/game?lang=ko"
	const unused = "http://unused.invalid/"
	const ranking = "http://wrs.welus.com/game/updaterank.asp"
	const unknown = "https://offline.invalid/"
	payload := []byte{255, 0, 21}
	out := []byte{0, 9, 255}
	requestHeader := HTTPProperty{Name: "x-request", Value: "game"}
	responseHeader := HTTPProperty{Name: "X-Reply", Value: "server"}
	record, err := NewServices(Config{ReplayMode: ReplayRecord})
	check(t, err)
	count := 0
	record.HTTPRoutes = testHTTPRoutes{
		match: func(rawURL string) bool { return rawURL == routed || rawURL == unused || rawURL == ranking },
		exchange: func(method, rawURL string, headers []HTTPProperty, body []byte) (int32, []HTTPProperty, []byte) {
			count++
			if (rawURL != routed && rawURL != ranking) || method != "POST" || !slices.Equal(body, payload) || !slices.Equal(headers, []HTTPProperty{requestHeader}) {
				t.Fatalf("request %s %s %+v %v", method, rawURL, headers, body)
			}
			// A caller may reuse its arguments. Guest memory is independent.
			body[0] = 3
			headers[0].Value = ""
			return 207, []HTTPProperty{responseHeader}, out
		},
	}
	run := func(s *Services) {
		t.Helper()
		if s.HandlesHTTPURL(unknown) || !s.HandlesHTTPURL(unused) {
			t.Fatal("incorrect routing of unopened URLs")
		}
		unusedID, err := s.OpenHandledHTTP(1, unused)
		check(t, err)
		// Interleave a connection that never starts with both kinds of routed request.
		for _, url := range []string{routed, ranking} {
			if !s.HandlesHTTPURL(url) {
				t.Fatal("no route", url)
			}
			id, err := s.OpenHandledHTTP(1, url)
			check(t, err)
			if url == routed {
				// A late open may use offline behavior even if the next replay entry
				// is the reply for an older handle at precisely the same URL.
				provider := s.HTTPRoutes
				if s.Replay.Mode() == ReplayRecord {
					s.HTTPRoutes = nil
				}
				offline, err := s.OpenHandledHTTP(1, url)
				check(t, err)
				if offline != 0 {
					t.Fatal("unhandled guest open consumed a service ID")
				}
				s.HTTPRoutes = provider
			}
			check(t, s.Network.SetHTTPRequest(1, id, "POST", []HTTPProperty{requestHeader}, payload))
			check(t, s.Network.BeginHTTP(1, id))
			handled, err := s.CompleteLocalHTTP(1, id)
			check(t, err)
			if !handled {
				t.Fatal("unhandled", url)
			}
			info, err := s.Network.HTTPInfo(1, id)
			check(t, err)
			header, ok := s.Network.HTTPResponseHeader(1, id, "x-reply")
			got, err := s.Network.HTTPRead(1, id, 16)
			check(t, err)
			if info.ResponseCode != 207 || !ok || header != "server" || !slices.Equal(got, out) || !slices.Equal(s.Network.http[id].requestBody, payload) || s.Network.http[id].requestHeaders["x-request"] != "game" {
				t.Fatalf("response for %s = %d/%q %v", url, info.ResponseCode, header, got)
			}
			check(t, s.Network.CloseHTTP(1, id, s.Events))
		}
		check(t, s.Network.CloseHTTP(1, unusedID, s.Events))
		if len(s.Network.rankings) != 0 {
			t.Fatal("mapped ranking request also updated built-in board")
		}
	}
	run(record)
	if count != 2 {
		t.Fatalf("exchanges = %d", count)
	}
	binary, err := record.MarshalBinary()
	check(t, err)
	copy, err := NewServices(Config{})
	check(t, err)
	check(t, copy.UnmarshalBinary(binary))
	if copy.HTTPRoutes != nil {
		t.Fatal("host configuration persisted in guest state")
	}
	play, err := NewServices(Config{})
	check(t, err)
	play.HTTPRoutes = testHTTPRoutes{} // Either host method would panic if invoked.
	replay := copy.Replay.Snapshot()
	replay.Mode = ReplayPlayback
	check(t, play.Replay.Restore(replay))
	run(play)
	if _, ok := play.Replay.Peek(); ok {
		t.Fatal("did not consume all routing decisions")
	}
}

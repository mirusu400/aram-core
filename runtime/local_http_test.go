package runtime

import (
	"strings"
	"testing"
)

func rankingRequest(t *testing.T, s *Services, rawURL, method, form string) (string, int32) {
	t.Helper()
	id, err := s.Network.OpenHTTP(1, rawURL)
	check(t, err)
	check(t, s.Network.SetHTTPRequest(1, id, method, nil, []byte(form)))
	check(t, s.Network.BeginHTTP(1, id))
	handled, err := s.CompleteLocalHTTP(1, id)
	check(t, err)
	if !handled {
		t.Fatal("expected ranking request to be handled")
	}
	info, err := s.Network.HTTPInfo(1, id)
	check(t, err)
	body, err := s.Network.HTTPRead(1, id, info.ResponseBytes)
	check(t, err)
	check(t, s.Network.CloseHTTP(1, id, s.Events))
	return string(body), info.ResponseCode
}

func TestLocalRankingPersonalBestAndSavedBoard(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	const base = "http://wrs.welus.com/game/"
	const prefix = "gamename=welusia&order=a&"
	for _, entry := range []string{"phonenumber=111&score=500", "phonenumber=222&score=300", "phonenumber=111&score=650"} {
		body, code := rankingRequest(t, s, base+"updaterank.asp", "POST", prefix+entry)
		if code != 200 || !strings.HasSuffix(body, "\r\n\r\n0") {
			t.Fatalf("update = %d %q", code, body)
		}
	}
	saved, err := s.MarshalBinary()
	check(t, err)
	restored, err := NewServices(Config{})
	check(t, err)
	check(t, restored.UnmarshalBinary(saved))
	body, code := rankingRequest(t, restored, base+"viewrank.asp", "POST", prefix+"phonenumber=111&count=1")
	if code != 200 || !strings.HasSuffix(body, "\r\n\r\n0|1|1|222|300|0|2|111|500") {
		t.Fatalf("top and personal rank = %d %q", code, body)
	}
	for _, form := range []string{"phonenumber=111%7C2&score=0", "phonenumber=111&score=-1", "phonenumber=111&score=overflow"} {
		_, code := rankingRequest(t, restored, base+"updaterank.asp", "POST", prefix+form)
		if code != 400 {
			t.Fatalf("invalid update status = %d", code)
		}
	}
	body, _ = rankingRequest(t, restored, base+"viewrank.asp", "POST", prefix+"phonenumber=333&count=5")
	if !strings.HasSuffix(body, "\r\n\r\n0|2|1|222|300|2|111|500|1") {
		t.Fatalf("anonymous view = %q", body)
	}
}

func TestLocalPristonRankingOrderAndEndpointIsolation(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	const endpoint = "http://www.dadumbi.com/nate_pte/rank.php"
	for _, test := range []struct{ query, rank string }{
		{"?p_num=1&id=A&level=2&exp=3", "00001"},
		{"?p_num=2&id=B&level=2&exp=6", "00001"},
		{"?p_num=3&id=C&level=3&exp=0", "00001"},
		{"?p_num=1&id=A&level=1&exp=10", "00003"},
		{"?p_num=1&id=A&level=2&exp=9", "00002"},
	} {
		body, code := rankingRequest(t, s, endpoint+test.query, "GET", "")
		if code != 200 || body != test.rank {
			t.Fatalf("report rank = %d %q, want %s", code, body, test.rank)
		}
	}
	for _, raw := range []string{"https://www.dadumbi.com/nate_pte/rank.php", endpoint + "x", "http://elsewhere.invalid/nate_pte/rank.php", "http://www.dadumbi.com:8080/nate_pte/rank.php"} {
		if IsLocalHTTPURL(raw) {
			t.Fatalf("unexpected handler for %s", raw)
		}
	}
}

func TestFailedLocalRankingResponseDoesNotRegisterScore(t *testing.T) {
	s, err := NewServices(Config{})
	check(t, err)
	id, err := s.Network.OpenHTTP(1, "http://wrs.welus.com/game/updaterank.asp")
	check(t, err)
	check(t, s.Network.SetHTTPRequest(1, id, "POST", nil, []byte("gamename=welusia&order=a&phonenumber=1&score=4")))
	check(t, s.Network.BeginHTTP(1, id))
	s.Events = NewEventBus(1, 16)
	_, err = s.Events.Enqueue(Event{Kind: EventApplication})
	check(t, err)
	if handled, err := s.CompleteLocalHTTP(1, id); !handled || err == nil {
		t.Fatalf("saturated completion = %t %v", handled, err)
	}
	if len(s.Network.rankings) != 0 {
		t.Fatal("failed response registered score")
	}
	info, err := s.Network.HTTPInfo(1, id)
	check(t, err)
	if info.State != ConnectionConnecting {
		t.Fatal("request can no longer be retried")
	}
}

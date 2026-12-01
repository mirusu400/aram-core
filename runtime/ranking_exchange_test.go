package runtime

import "testing"

func TestSharedRankingResponseReplaysWithoutHostIO(t *testing.T) {
	config := Config{ReplayMode: ReplayRecord}
	s, err := NewServices(config)
	check(t, err)
	s.RankingExchange = func(string, string, []byte) (int32, []byte) {
		return 200, []byte("00017")
	}
	const url = "http://www.dadumbi.com/nate_pte/rank.php?p_num=1&id=A&level=2&exp=3"
	recorded, code := rankingRequest(t, s, url, "GET", "")
	if recorded != "00017" || code != 200 {
		t.Fatalf("live response %d %q", code, recorded)
	}
	log := s.Replay.Snapshot()
	log.Mode, config.ReplayMode = ReplayPlayback, ReplayPlayback
	playback, err := NewServices(config)
	check(t, err)
	check(t, playback.Replay.Restore(log))
	playback.RankingExchange = func(string, string, []byte) (int32, []byte) {
		t.Fatal("replay contacted the ranking server")
		return 0, nil
	}
	body, code := rankingRequest(t, playback, url, "GET", "")
	if body != recorded || code != 200 || playback.Replay.Snapshot().Cursor != uint32(len(log.Entries)) {
		t.Fatalf("replayed response %d %q", code, body)
	}
}

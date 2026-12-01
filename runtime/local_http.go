package runtime

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	welusiaBoard      = "welusia"
	pristonBoard      = "priston"
	maxRankingEntries = 1024
)

// RankingEntry holds a personal best on a machine-local scoreboard. Entries are
// ordered by board and player for deterministic save states and tie-breaking.
type RankingEntry struct {
	Board      string
	Player     string
	Score      int64
	Experience int64
}

func validRankings(entries []RankingEntry) bool {
	if len(entries) > maxRankingEntries {
		return false
	}
	for i, entry := range entries {
		if entry.Score < 0 || entry.Experience < 0 {
			return false
		}
		switch entry.Board {
		case welusiaBoard:
			if !validPhone(entry.Player) || entry.Experience != 0 {
				return false
			}
		case pristonBoard:
			if len(entry.Player) != 64 || strings.Trim(entry.Player, "0123456789abcdef") != "" {
				return false
			}
		default:
			return false
		}
		if i > 0 && (entries[i-1].Board > entry.Board ||
			(entries[i-1].Board == entry.Board && entries[i-1].Player >= entry.Player)) {
			return false
		}
	}
	return true
}

func validPhone(player string) bool {
	return len(player) > 0 && len(player) <= 20 && strings.Trim(player, "0123456789") == ""
}

type rankingEndpoint uint8

const (
	noRanking rankingEndpoint = iota
	welusiaUpdate
	welusiaView
	pristonReport
)

func matchRankingEndpoint(u *url.URL) rankingEndpoint {
	if u.Scheme != "http" || u.User != nil || u.Fragment != "" ||
		(u.Port() != "" && u.Port() != "80") {
		return noRanking
	}
	switch strings.ToLower(u.Hostname()) {
	case "wrs.welus.com":
		switch u.EscapedPath() {
		case "/game/updaterank.asp":
			return welusiaUpdate
		case "/game/viewrank.asp":
			return welusiaView
		}
	case "www.dadumbi.com":
		if u.EscapedPath() == "/nate_pte/rank.php" {
			return pristonReport
		}
	}
	return noRanking
}

// IsLocalHTTPURL reports whether this exact HTTP destination has a modeled server.
func IsLocalHTTPURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && matchRankingEndpoint(u) != noRanking
}

// CompleteLocalHTTP answers a recognized pending request. Both the server
// change and replay-aware completion take effect only if the response queues.
func (s *Services) CompleteLocalHTTP(owner OwnerID, id ServiceID) (bool, error) {
	request, err := s.Network.request(owner, id)
	if err != nil {
		return false, err
	}
	routed := s.explicitHTTPRoute(request.url, replayHTTPRouted)
	if !routed && !IsLocalHTTPURL(request.url) {
		return false, nil
	}
	if request.state != ConnectionConnecting {
		return true, fmt.Errorf("%w: HTTP request must be pending", ErrInvalidState)
	}
	if routed {
		var headers []HTTPProperty
		var body []byte
		code := int32(200)
		if s.Replay.Mode() != ReplayPlayback {
			code, headers, body = s.HTTPRoutes.Exchange(request.method, request.url, sortedProperties(request.requestHeaders), slices.Clone(request.requestBody))
		}
		return true, s.completeHTTPResponse(owner, id, code, headers, body, s.Clock.Monotonic(), replayHTTPRouted, routeIdentity(request.url))
	}
	rankings, payload, code := ResolveRankingRequest(s.Network.rankings, request.method, request.url, request.requestBody)
	if s.RankingExchange != nil && s.Replay.Mode() != ReplayPlayback {
		code, payload = s.RankingExchange(request.method, request.url, slices.Clone(request.requestBody))
	}
	headers := []HTTPProperty{
		{Name: "Content-Type", Value: "text/plain"},
		{Name: "Content-Length", Value: strconv.Itoa(len(payload))},
	}
	if err := s.CompleteHTTPResponse(owner, id, code, headers, payload, s.Clock.Monotonic()); err != nil {
		return true, err
	}
	if request.responseCode >= 200 && request.responseCode < 300 {
		s.Network.rankings = rankings
	}
	return true, nil
}

// RankingExchange optionally supplies a shared scoreboard response for an
// explicitly modeled destination. Playback consumes its recorded response.
type RankingExchange func(method, rawURL string, body []byte) (int32, []byte)

// ValidRankingEntries checks a stored board before a ranking server opens it.
func ValidRankingEntries(entries []RankingEntry) bool { return validRankings(entries) }

// ResolveRankingRequest is the same wire protocol used by the offline model
// and a shared server. It never mutates entries supplied by the caller.
func ResolveRankingRequest(entries []RankingEntry, method, rawURL string, payload []byte) ([]RankingEntry, []byte, int32) {
	u, err := url.Parse(rawURL)
	if err != nil || matchRankingEndpoint(u) == noRanking {
		return entries, nil, 404
	}
	endpoint := matchRankingEndpoint(u)
	request := &modeledHTTP{method: method, requestBody: payload}
	var body string
	var code int32
	if endpoint == pristonReport {
		entries, body, code = pristonRanking(entries, request, u)
	} else {
		entries, body, code = welusiaRanking(entries, request, endpoint)
		// The SKT POST stream reader consumes an HTTP header inside the
		// response payload and decodes the bytes after its blank line.
		body = fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	return entries, []byte(body), code
}

// A lower clear time wins in Welusia. Priston Tale ranks first by level,
// then by experience. Equal records are ordered by their stable player key.
func betterRecord(a, b RankingEntry) bool {
	if a.Board == welusiaBoard {
		return a.Score < b.Score
	}
	if a.Score == b.Score {
		return a.Experience > b.Experience
	}
	return a.Score > b.Score
}

func recordBest(entries []RankingEntry, entry RankingEntry) ([]RankingEntry, bool) {
	i := sort.Search(len(entries), func(i int) bool {
		return entries[i].Board > entry.Board || entries[i].Board == entry.Board && entries[i].Player >= entry.Player
	})
	if i < len(entries) && entries[i].Board == entry.Board && entries[i].Player == entry.Player {
		if betterRecord(entry, entries[i]) {
			entries = slices.Clone(entries)
			entries[i] = entry
		}
		return entries, true
	}
	if len(entries) == maxRankingEntries {
		return entries, false
	}
	return slices.Insert(slices.Clone(entries), i, entry), true
}

func numericField(form url.Values, name string) (int64, bool) {
	value, err := strconv.ParseInt(form.Get(name), 10, 64)
	return value, err == nil && value >= 0
}

func welusiaRanking(entries []RankingEntry, r *modeledHTTP, endpoint rankingEndpoint) ([]RankingEntry, string, int32) {
	if r.method != "POST" {
		return entries, "1", 405
	}
	if len(r.requestBody) > 2048 {
		return entries, "1", 400
	}
	form, err := url.ParseQuery(string(r.requestBody))
	phone := form.Get("phonenumber")
	if err != nil || form.Get("gamename") != welusiaBoard || form.Get("order") != "a" || !validPhone(phone) {
		return entries, "1", 400
	}
	if endpoint == welusiaUpdate {
		score, ok := numericField(form, "score")
		if !ok {
			return entries, "1", 400
		}
		updated, ok := recordBest(entries, RankingEntry{Board: welusiaBoard, Player: phone, Score: score})
		if !ok {
			return entries, "1", 503
		}
		return updated, "0", 200
	}
	count, ok := numericField(form, "count")
	if !ok || count == 0 {
		return entries, "1", 400
	}
	var board []RankingEntry
	for _, row := range entries {
		if row.Board == welusiaBoard {
			board = append(board, row)
		}
	}
	sort.SliceStable(board, func(i, j int) bool { return betterRecord(board[i], board[j]) })
	limit := min(count, int64(len(board)))
	var body strings.Builder
	fmt.Fprintf(&body, "0|%d", limit)
	personal := "|1"
	for i, row := range board {
		if int64(i) >= limit && row.Player != phone {
			continue
		}
		fields := fmt.Sprintf("|%d|%s|%d", i+1, row.Player, row.Score)
		if int64(i) < limit {
			body.WriteString(fields)
		}
		if row.Player == phone {
			personal = "|0" + fields
		}
	}
	body.WriteString(personal)
	return entries, body.String(), 200
}

func pristonRanking(entries []RankingEntry, r *modeledHTTP, u *url.URL) ([]RankingEntry, string, int32) {
	if r.method != "GET" {
		return entries, "", 405
	}
	form, err := url.ParseQuery(u.RawQuery)
	level, levelOK := numericField(form, "level")
	exp, expOK := numericField(form, "exp")
	phone, player := form.Get("p_num"), form.Get("id")
	if err != nil || !levelOK || !expOK || !validPhone(phone) || player == "" || len(player) > 128 {
		return entries, "", 400
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(phone+"\x00"+player)))
	entry := RankingEntry{Board: pristonBoard, Player: key, Score: level, Experience: exp}
	updated, ok := recordBest(entries, entry)
	if !ok {
		return entries, "", 503
	}
	for _, row := range updated {
		if row.Board == pristonBoard && row.Player == key {
			entry = row
			break
		}
	}
	rank := 1
	for _, row := range updated {
		if row.Board == pristonBoard && (betterRecord(row, entry) || row.Score == entry.Score && row.Experience == entry.Experience && row.Player < entry.Player) {
			rank++
		}
	}
	// Report.dbConNgetRank displays the returned text, rejecting bodies of four
	// bytes or fewer. A five-digit decimal position fits this contract.
	return updated, fmt.Sprintf("%05d", rank), 200
}

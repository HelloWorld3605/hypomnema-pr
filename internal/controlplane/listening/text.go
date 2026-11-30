package listening

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Text as this package compares it. Vietnamese is written with combining marks that a page may send composed or
// decomposed, so text is put in NFKC and case-folded first, as obsei normalizes a record's text
// (core/record.py:22-23, llm/embed.py:41). A word is a run of letters, marks and digits. Go's regexp \w is ASCII-only
// and would cut "đăng" into pieces; Python's \w, which last30days uses, is Unicode but has no combining mark, so it
// cuts decomposed Vietnamese the same way. No reference handles Vietnamese: without this, Vietnamese words are wrong.
// A Chinese, Japanese or Korean run has no spaces between its words, so it is cut into character bigrams, as
// last30days does when jieba is absent (cjk.py:10-19, 74-107); jieba is optional there and has no Go port in this
// repository.

const (
	// maxTextRunes cuts an item's text: last30days keeps a Reddit post's first 400 characters as its snippet
	// (normalize.py:399-400).
	maxTextRunes = 400
)

// chineseStopwords are last30days' Chinese function words (cjk.CHINESE_STOPWORDS, cjk.py:37-47).
var chineseStopwords = strings.Fields("的 了 和 是 在 我 有 也 就 不 人 都 一 一个 上 很 到 说 要 去 你 会 着 没有 看 好 自己 " +
	"这 那 这个 那个 什么 怎么 为什么 以及 或者 但是 因为 所以 如果 可以 这样 那样 他们 我们 你们 它 她 他 吗 呢 吧 啊 哦 嗯 与 " +
	"及 等 被 把 让 给 向 还 再 又 从 对 为 以 之 其 中")

// stopwords are last30days' for duplicates and clusters (dedupe.STOPWORDS, lib/dedupe.py:9-34): English, and its
// Chinese function words. No reference has a Vietnamese list.
var stopwords = set(append(strings.Fields("the a an to for how is in of on and with from by at this that it what are "+
	"do can"), chineseStopwords...))

// relevanceStopwords are last30days' for relevance (relevance.STOPWORDS, lib/relevance.py:15-28): English, Hebrew
// and Chinese function words.
var relevanceStopwords = set(append(strings.Fields("the a an to for how is in of on and with from by at this that "+
	"it my your i me we you what are do can its be or not no so if but about all just get has have was will "+
	"את של על עם אל כי לא הוא היא הם הן אנו אנחנו זה זו זאת כל יש אין כבר רק גם כן אם או אבל כך מה מי איך למה כמה "+
	"היה הייתה היו יהיה יהיו ה ב ל מ כ ו ש"), chineseStopwords...))

// synonyms widen a query's words both ways (last30days relevance.SYNONYMS, lib/relevance.py:44-61).
var synonyms = map[string][]string{
	"hip": {"rap", "hiphop"}, "hop": {"rap", "hiphop"}, "rap": {"hip", "hop", "hiphop"},
	"hiphop": {"rap", "hip", "hop"}, "js": {"javascript"}, "javascript": {"js"}, "ts": {"typescript"},
	"typescript": {"ts"}, "ai": {"artificial", "intelligence"}, "ml": {"machine", "learning"},
	"react": {"reactjs"}, "reactjs": {"react"}, "svelte": {"sveltejs"}, "sveltejs": {"svelte"}, "vue": {"vuejs"},
	"vuejs": {"vue"},
}

// isCJK says a rune is a CJK ideograph, kana or hangul (last30days cjk._CJK_CHARS, cjk.py:30).
func isCJK(r rune) bool {
	return r >= 0x3400 && r <= 0x4DBF || r >= 0x4E00 && r <= 0x9FFF || r >= 0xF900 && r <= 0xFAFF ||
		r >= 0x3040 && r <= 0x30FF || r >= 0xAC00 && r <= 0xD7AF
}

func hasCJK(s string) bool {
	return strings.IndexFunc(s, isCJK) >= 0
}

// segment is the normalized text's tokens, in order: a CJK run's character bigrams (a run of one character, itself),
// any other run whole (last30days cjk.segment and _cjk_tokens without jieba, cjk.py:74-107).
func segment(normalized string) []string {
	var out []string

	for w := range strings.FieldsSeq(normalized) {
		if !hasCJK(w) {
			out = append(out, w)

			continue
		}

		r := []rune(w)
		for i := 0; i < len(r); {
			j := i
			cjk := isCJK(r[i])

			for j < len(r) && isCJK(r[j]) == cjk {
				j++
			}

			run := r[i:j]

			switch {
			case !cjk || len(run) == 1:
				out = append(out, string(run))
			default:
				for k := 0; k+2 <= len(run); k++ {
					out = append(out, string(run[k:k+2]))
				}
			}

			i = j
		}
	}

	return out
}

// normalize is text in NFKC, case-folded, with every run that is not a word made one space.
func normalize(text string) string {
	text = strings.ToLower(norm.NFKC.String(text))

	var b strings.Builder

	space := true

	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) {
			b.WriteRune(r)

			space = false

			continue
		}

		if !space {
			b.WriteByte(' ')

			space = true
		}
	}

	return strings.TrimSpace(b.String())
}

// words are the normalized text's tokens of two letters or more that are not stopwords (last30days
// dedupe._tokenize: segmented, len > 1, not a stopword).
func words(normalized string) []string {
	var out []string

	for _, w := range segment(normalized) {
		if len([]rune(w)) > 1 && !stopwords[w] {
			out = append(out, w)
		}
	}

	return out
}

func set(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, it := range items {
		out[it] = true
	}

	return out
}

// trigrams are the normalized text's character 3-grams (last30days dedupe._ngrams_of_normalized).
func trigrams(normalized string) map[string]bool {
	r := []rune(normalized)
	if len(r) < 3 {
		if len(r) == 0 {
			return map[string]bool{}
		}

		return map[string]bool{normalized: true}
	}

	out := make(map[string]bool, len(r))
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = true
	}

	return out
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}

	both := 0

	for k := range a {
		if b[k] {
			both++
		}
	}

	return float64(both) / float64(len(a)+len(b)-both)
}

// prepared is a text's trigrams and words, for repeated comparisons (last30days dedupe._PreparedText).
type prepared struct {
	grams map[string]bool
	words map[string]bool
}

func prepare(text string) prepared {
	n := normalize(text)

	return prepared{grams: trigrams(n), words: set(words(n))}
}

// similarity is the larger of the trigram and the word Jaccard (last30days dedupe.prepared_similarity).
func (p prepared) similarity(o prepared) float64 {
	return math.Max(jaccard(p.grams, o.grams), jaccard(p.words, o.words))
}

// Similarity is how alike two texts are, from 0 to 1. With a topic, the topic's words are taken out of both first and
// texts left with fewer than two words are not alike, since every item names the topic: last30days-cn
// dedupe.event_similarity and strip_query_terms (lib/dedupe.py:137-166).
func Similarity(a, b, topic string) float64 {
	if topic != "" {
		a, b = withoutTopic(a, topic), withoutTopic(b, topic)
		if len(words(a)) < 2 || len(words(b)) < 2 {
			return 0
		}
	}

	return prepare(a).similarity(prepare(b))
}

// withoutTopic is the normalized text without the topic's phrase, written with or without its spaces, and its tokens
// (last30days-cn dedupe.strip_query_terms, lib/dedupe.py:137-154).
func withoutTopic(text, topic string) string {
	text, topic = normalize(text), normalize(topic)
	if topic == "" {
		return text
	}

	for _, phrase := range []string{topic, strings.ReplaceAll(topic, " ", "")} {
		text = strings.ReplaceAll(text, phrase, " ")
	}

	drop := set(segment(topic))

	var kept []string

	for _, w := range segment(text) {
		if !drop[w] {
			kept = append(kept, w)
		}
	}

	return strings.Join(kept, " ")
}

// relevanceFloor is the relevance under which an item is off-topic; a match on generic words alone stays under it
// (last30days RELEVANCE_FLOOR and GENERIC_ONLY_CAP, lib/relevance.py:35-39).
const (
	relevanceFloor = 0.1
	genericOnlyCap = relevanceFloor - 0.01
)

// relevanceTokens are the normalized text's tokens for relevance, widened by their synonyms (last30days
// relevance.tokenize, lib/relevance.py:93-108).
func relevanceTokens(normalized string) map[string]bool {
	out := map[string]bool{}

	for _, w := range segment(normalized) {
		if len([]rune(w)) < 2 || relevanceStopwords[w] {
			continue
		}

		out[w] = true

		for _, s := range synonyms[w] {
			out[s] = true
		}
	}

	return out
}

// relevance is how much of a query a text holds, from 0 to 1: last30days token_overlap_relevance
// (lib/relevance.py:137-220), its coverage, informative-word coverage, precision and phrase bonus, a match on
// generic words alone capped under the relevance floor, rounded to two places as it is.
func relevance(query, text string) float64 {
	nq, nt := normalize(query), normalize(text)
	q, t := relevanceTokens(nq), relevanceTokens(nt)

	if len(q) == 0 {
		return 0.5
	}

	overlap, informative, informativeOverlap := 0, 0, 0

	for w := range q {
		if t[w] {
			overlap++
		}

		if !lowSignalQuery[w] {
			informative++

			if t[w] {
				informativeOverlap++
			}
		}
	}

	if overlap == 0 {
		return 0
	}

	// A query of generic words only counts them all as informative (PreparedQuery, lib/relevance.py:128-129).
	if informative == 0 {
		informative, informativeOverlap = len(q), overlap
	}

	coverage := float64(overlap) / float64(len(q))
	precision := float64(overlap) / float64(max(1, min(len(t), len(q)+4)))
	base := 0.55*math.Pow(coverage, 1.35) + 0.25*float64(informativeOverlap)/float64(informative) + 0.20*precision

	if informativeOverlap == 0 {
		return round2(min(genericOnlyCap, base))
	}

	bonus := 0.0

	contained := strings.Contains(nt, nq)
	if !contained && hasCJK(nq) {
		contained = strings.Contains(strings.ReplaceAll(nt, " ", ""), strings.ReplaceAll(nq, " ", ""))
	}

	if contained {
		bonus = 0.16
		if strings.Contains(nq, " ") {
			bonus = 0.12
		}
	}

	return round2(min(1, base+bonus))
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

// NormalizeURL is an address as duplicates share it: scheme and host lowercased, "www.", "old." and "m." left off,
// the fragment and utm_* parameters dropped, the other parameters sorted, the path's last "/" dropped (last30days
// fusion._normalize_url, lib/fusion.py:35-63). A Reddit thread is its thread's key, whatever form its address takes
// (last30days reddit_refs.thread_key).
func NormalizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if key := redditThreadKey(raw); key != "" {
		return key
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}

	host := strings.ToLower(u.Host)

	for {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(host, "www."), "old."), "m.")
		if trimmed == host {
			break
		}

		host = trimmed
	}

	q := u.Query()
	for k := range q {
		if strings.HasPrefix(strings.ToLower(k), "utm_") {
			q.Del(k)
		}
	}

	// The path and the query stay encoded, as the reference's urlencode keeps them: unescaped, "?q=a%26z%3Dc" and
	// "?q=a&z=c", two searches, would read the same.
	out := strings.ToLower(u.Scheme) + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
	if query := q.Encode(); query != "" {
		out += "?" + query
	}

	return out
}

// The hosts and forms of a Reddit thread's address (last30days reddit_refs.canonical_thread, lib/reddit_refs.py).
var (
	redditDomains = []string{redditDomain, redditShortDomain}
	redditHosts   = []string{
		redditDomain, "www.reddit.com", "old.reddit.com", "new.reddit.com", "np.reddit.com", "m.reddit.com",
		"sh.reddit.com",
	}
	redditShortHosts = []string{redditShortDomain, "www." + redditShortDomain}
	redditID         = regexp.MustCompile(`^[0-9a-z]{1,13}$`)
	subredditName    = regexp.MustCompile(`^[A-Za-z0-9_]{2,21}$`)
)

// redditThread is a Reddit thread address's post id and subreddit; ok is false for another address, a share link
// or a profile.
func redditThread(raw string) (id, subreddit string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", "", false
	}

	host := strings.ToLower(u.Hostname())

	var segments []string

	for s := range strings.SplitSeq(u.Path, "/") {
		if s != "" {
			segments = append(segments, s)
		}
	}

	if slices.Contains(redditShortHosts, host) {
		if len(segments) == 1 && redditID.MatchString(strings.ToLower(segments[0])) {
			return strings.ToLower(segments[0]), "", true
		}

		return "", "", false
	}

	if !slices.Contains(redditHosts, host) {
		return "", "", false
	}

	if len(segments) >= 2 && strings.EqualFold(segments[0], "r") {
		if !subredditName.MatchString(segments[1]) {
			return "", "", false
		}

		subreddit = segments[1]
		segments = segments[2:]
	}

	if len(segments) < 2 || !strings.EqualFold(segments[0], "comments") {
		return "", "", false
	}

	id = strings.TrimPrefix(strings.ToLower(segments[1]), "t3_")
	if !redditID.MatchString(id) {
		return "", "", false
	}

	return id, subreddit, true
}

// redditThreadKey is the key every address of one Reddit thread shares; empty for another address.
func redditThreadKey(raw string) string {
	id, _, ok := redditThread(raw)
	if !ok {
		return ""
	}

	return "https://reddit.com/comments/" + id
}

// itemID is an item's stable id: a hash of its source and native id (obsei Record.make_id, core/record.py:74-76).
func itemID(source, nativeID string) string {
	sum := sha256.Sum256([]byte(source + "\x1f" + nativeID))

	return "it_" + hex.EncodeToString(sum[:8])
}

// clip cuts text to n characters on one line.
func clip(text string, n int) string {
	text = strings.Join(strings.Fields(text), " ")

	r := []rune(text)
	if len(r) <= n {
		return text
	}

	return string(r[:n]) + "…"
}

// lowSignalQuery are words that carry no relevance on their own (last30days LOW_SIGNAL_QUERY_TOKENS,
// lib/relevance.py:78-90); lowSignal adds its grounding's "still" and "work" (lib/rerank.py:220), words that name no
// entity.
var (
	lowSignalQuery = set(strings.Fields("advice animation animations best chance chances code compare comparison " +
		"differences explain guide guides how latest news odds opinion opinions prediction predictions probability " +
		"probabilities prompt prompting prompts rate review reviews thoughts tip tips tutorial tutorials update " +
		"updates use using versus vs worth 30 current days describing especially evidence exist follow hands last " +
		"matter most new people real recent relevant running up world"))
	lowSignal = func() map[string]bool {
		out := maps.Clone(lowSignalQuery)
		out["still"], out["work"] = true, true

		return out
	}()
)

// namesTopic says a text names the topic: last30days names_topic and _entity_grounded (reddit_discover.py:394-402,
// rerank.py:924-971). The topic's first word, when it is longer than three letters and names something, must be in
// the text; a topic headed by a short or generic word is checked by its later words of six letters or more when it
// has four words or more, and passes otherwise, so a short name is never refused for want of a safe anchor.
func namesTopic(text, topic string) bool {
	tokens := strings.Fields(normalize(topic))
	if len(tokens) == 0 {
		return true
	}

	haystack := normalize(text)
	if head := tokens[0]; len([]rune(head)) > 3 && !lowSignal[head] {
		return strings.Contains(haystack, head)
	}

	if len(tokens) < 4 {
		return true
	}

	anchored := false
	padded := " " + haystack

	for _, t := range tokens[1:] {
		if len([]rune(t)) < 6 || stopwords[t] || lowSignal[t] {
			continue
		}

		anchored = true

		if strings.Contains(padded, " "+t) {
			return true
		}
	}

	return !anchored
}

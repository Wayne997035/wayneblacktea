package discordbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
	"unicode"

	"github.com/bwmarrin/discordgo"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
)

// Bot listens for commands and bridges Discord → wayneblacktea REST API.
type Bot struct {
	session      *discordgo.Session
	analyzer     *Analyzer
	apiURL       string
	apiKey       string
	guildID      string // if set, slash commands are registered guild-scoped (instant); otherwise global (~1h)
	httpClient   *http.Client
	allowedUsers map[string]struct{} // user-ID allowlist; fail-closed when bot token is set
}

// ParseAllowedUserIDs splits a comma-separated list of Discord user IDs into a
// lookup set. Whitespace around each entry is trimmed; empty entries are
// dropped. Returns an empty (non-nil) map when input is blank.
func ParseAllowedUserIDs(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

// isAuthorised returns true when userID is in the allowlist. Fail-closed: an
// empty allowlist denies everyone.
func (b *Bot) isAuthorised(userID string) bool {
	if len(b.allowedUsers) == 0 {
		return false
	}
	_, ok := b.allowedUsers[userID]
	return ok
}

var slashCommands = []*discordgo.ApplicationCommand{
	{
		Name:        "analyze",
		Description: "Fetch a URL or analyze text, save to knowledge base if valuable",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "input", Description: "URL or text to analyze", Required: true},
		},
	},
	{
		Name:        "note",
		Description: "Save a quick TIL note directly to knowledge base",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "text", Description: "What you learned", Required: true},
		},
	},
	{
		Name:        "search",
		Description: "Search your knowledge base",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "query", Description: "Search query", Required: true},
		},
	},
	{
		Name:        "recent",
		Description: "List your 5 most recently saved knowledge items",
	},
	{
		Name:        "review",
		Description: "Save a new FSRS concept card — adds it to today's spaced-repetition review queue",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "title", Description: "Concept title", Required: true},
			{Type: discordgo.ApplicationCommandOptionString, Name: "content", Description: "What you want to remember", Required: true},
			{Type: discordgo.ApplicationCommandOptionString, Name: "tags", Description: "Comma-separated tags (optional)"},
		},
	},
	{
		Name:        "save-anyway",
		Description: "Force-save a URL or text as a bookmark, skipping analysis (LV=null)",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionString, Name: "input", Description: "URL or text to save directly", Required: true},
		},
	},
}

// New creates and configures a Bot but does not connect yet.
//
// llmClient is the provider-neutral chain used by /analyze. Pass nil to run
// the bot in memory-only mode — /analyze will reply with a "no provider
// configured" message instead of panicking.
//
// guildID: if non-empty, slash commands are registered guild-scoped (visible
// instantly); if empty, they are registered globally (up to 1 hour to
// propagate).
//
// allowedUserIDs is a comma-separated list of Discord user IDs that may invoke
// the bot. When botToken is non-empty but the allowlist is empty, New returns
// an error — this prevents accidentally exposing the bot to every Discord user
// who shares a guild. The allowlist is the canonical authz boundary; all other
// guards (rate limits, content filters) are defence-in-depth.
func New(botToken, apiURL, apiKey, guildID, allowedUserIDs string, llmClient llm.JSONClient) (*Bot, error) {
	allow := ParseAllowedUserIDs(allowedUserIDs)
	if botToken != "" && len(allow) == 0 {
		return nil, fmt.Errorf("discord bot misconfigured: DISCORD_BOT_TOKEN set but DISCORD_ALLOWED_USER_IDS empty (fail-closed)")
	}
	s, err := discordgo.New("Bot " + botToken)
	if err != nil {
		return nil, fmt.Errorf("create discord session: %w", err)
	}
	b := &Bot{
		session:      s,
		analyzer:     NewAnalyzer(llmClient),
		apiURL:       strings.TrimRight(apiURL, "/"),
		apiKey:       apiKey,
		guildID:      guildID,
		httpClient:   newBotHTTPClient(),
		allowedUsers: allow,
	}
	s.AddHandler(recoverHandler("onMessage", b.onMessage))
	s.AddHandler(recoverHandler("onInteraction", b.onInteraction))
	s.Identify.Intents = discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages | discordgo.IntentMessageContent
	return b, nil
}

// recoverHandler wraps a discordgo event handler so a panic inside it cannot
// take the process down.
//
// discordgo dispatches every registered handler on its own goroutine — its
// event.go does `go eh.eventHandler.Handle(s, i)` whenever Session.SyncEvents
// is false, which is the default and which this bot never changes. A panic on
// a goroutine that nobody recovers is fatal to the entire program, so a single
// malformed event could kill the HTTP server, the MCP endpoint and the
// scheduler along with the bot. The library itself recovers nothing: `recover(`
// appears zero times in the whole discordgo tree.
//
// This is deliberately separate from the recover() inside startBotAndHealth
// (cmd/server/main.go): that one only covers the startup call, and is on a
// different goroutine from the ones created here. It cannot see these panics —
// a recover only catches panics from its own goroutine's stack.
//
// Generic over the event type so the returned function keeps the exact
// concrete signature discordgo reflects on when deciding which events to
// route here. A non-generic wrapper taking `any` would silently never be
// called.
func recoverHandler[T any](name string, h func(*discordgo.Session, T)) func(*discordgo.Session, T) {
	return func(s *discordgo.Session, e T) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("discord bot: handler panicked, event dropped",
					"handler", name, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		h(s, e)
	}
}

func newBotHTTPClient() *http.Client {
	// Plain client for internal API calls to b.apiURL (operator-configured endpoint).
	// External URL fetching for content analysis uses FetchURL() which has its own SafeHTTPClient.
	return &http.Client{Timeout: 30 * time.Second}
}

// ErrSessionStateUnavailable is returned by Start when session.Open()
// succeeds but session.State.User is still nil. [F185-05]
//
// Discord can send op 9 (Invalid Session) while the bot is being
// rate-limited; discordgo resends identify and Open() returns (nil, nil)
// without necessarily having received a full READY payload — non-READY/
// non-RESUMED frames are only logged as warnings inside discordgo, not
// treated as an Open() failure. Without this guard, the next line would
// dereference session.State.User while it is still nil.
var ErrSessionStateUnavailable = errors.New("session state unavailable")

// Start opens the WebSocket connection and registers slash commands.
func (b *Bot) Start() error {
	if err := b.session.Open(); err != nil {
		return fmt.Errorf("open discord session: %w", err)
	}
	selfID, ok := selfUserID(b.session)
	if !ok {
		slog.Warn("discord bot: session opened but State.User unavailable, skipping slash command registration")
		return ErrSessionStateUnavailable
	}
	scope := "global"
	if b.guildID != "" {
		scope = "guild:" + b.guildID
	}
	for _, cmd := range slashCommands {
		if _, err := b.session.ApplicationCommandCreate(selfID, b.guildID, cmd); err != nil {
			slog.Warn("register slash command failed", "cmd", cmd.Name, "scope", scope, "err", err)
		}
	}
	slog.Info("slash commands registered")
	return nil
}

// selfUserID returns a copy of the bot's own user ID, and false until READY has
// filled it in. It is the only way this package reads that ID: discordgo writes
// State under State's lock from its own goroutine. [F1224-196]
func selfUserID(s *discordgo.Session) (string, bool) {
	if s.State == nil {
		return "", false
	}
	s.State.RLock()
	defer s.State.RUnlock()
	if s.State.User == nil {
		return "", false
	}
	return s.State.User.ID, true
}

// discordStopTimeout caps how long Stop waits for session.Close().
const discordStopTimeout = 5 * time.Second

// Stop closes the Discord session gracefully, waiting at most
// discordStopTimeout. session.Close() needs the session lock, which discordgo's
// Open() holds across an un-deadlined read (including every reconnect), so a
// direct call could block shutdown forever. After a timeout the closing
// goroutine is left to end with the process. [F1224-195]
func (b *Bot) Stop() {
	done := make(chan error, 1)
	go func() { done <- b.session.Close() }()
	select {
	case <-done: // the Close error is deliberately ignored
	case <-time.After(discordStopTimeout):
		slog.Warn("discord bot: session close timed out, continuing shutdown", "timeout", discordStopTimeout)
	}
}

func (b *Bot) onInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionApplicationCommand {
		return
	}
	// Authz gate: only allowlisted Discord user IDs may invoke commands.
	// i.User is set for DM interactions; i.Member.User is set inside a guild.
	userID := ""
	switch {
	case i.User != nil:
		userID = i.User.ID
	case i.Member != nil && i.Member.User != nil:
		userID = i.Member.User.ID
	}
	if !b.isAuthorised(userID) {
		slog.Warn("discord bot: rejected unauthorized interaction", "user_id", userID)
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: "Unauthorized."},
		})
		return
	}
	// Acknowledge immediately so Discord doesn't time out
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	})

	data := i.ApplicationCommandData()
	optStr := func(name string) string {
		for _, o := range data.Options {
			if o.Name == name {
				return o.StringValue()
			}
		}
		return ""
	}

	var msg string
	switch data.Name {
	case "analyze":
		msg = b.runAnalyze(optStr("input"))
	case "note":
		msg = b.runNote(optStr("text"))
	case "search":
		msg = b.runSearch(optStr("query"))
	case "recent":
		msg = b.runRecent()
	case "review":
		msg = b.runReview(optStr("title"), optStr("content"), optStr("tags"))
	case "save-anyway":
		msg = b.runSaveAnyway(optStr("input"))
	}

	_, _ = s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{Content: msg})
}

func (b *Bot) onMessage(s *discordgo.Session, m *discordgo.MessageCreate) {
	// Guard every hop before dereferencing. The self-message check is the
	// first thing every incoming message runs through, so a nil anywhere on
	// this chain panics on discordgo's handler goroutine — which, before
	// recoverHandler existed, killed the whole process.
	//
	// None of these three are hypothetical: Session.State is nil whenever
	// state tracking is disabled, State.User stays nil until READY lands
	// (the same window Start guards for slash-command registration), and
	// MessageCreate.Author is nil on message types that carry no author.
	//
	// Bailing out on an unknown self-identity is the safe direction: the
	// worst case is that the bot ignores its own message, versus looping on
	// its own output if it guessed the other way.
	if m.Author == nil {
		return
	}
	if selfID, ok := selfUserID(s); !ok || m.Author.ID == selfID {
		return
	}
	// Authz gate: silently drop messages from non-allowlisted users.
	if !b.isAuthorised(m.Author.ID) {
		return
	}

	text := strings.TrimSpace(m.Content)
	switch {
	case strings.HasPrefix(text, "!analyze "):
		b.handleAnalyze(s, m.ChannelID, strings.TrimPrefix(text, "!analyze "))
	case strings.HasPrefix(text, "!note "):
		b.handleNote(s, m.ChannelID, strings.TrimPrefix(text, "!note "))
	case strings.HasPrefix(text, "!search "):
		b.handleSearch(s, m.ChannelID, strings.TrimPrefix(text, "!search "))
	case text == "!recent":
		b.handleRecent(s, m.ChannelID)
	case strings.HasPrefix(text, "!review "):
		b.handleReview(s, m.ChannelID, strings.TrimPrefix(text, "!review "))
	}
}

func (b *Bot) handleAnalyze(s *discordgo.Session, channelID, input string) {
	reply(s, channelID, "Fetching...")
	reply(s, channelID, b.runAnalyze(input))
}

func (b *Bot) handleNote(s *discordgo.Session, channelID, text string) {
	reply(s, channelID, b.runNote(text))
}

func (b *Bot) handleSearch(s *discordgo.Session, channelID, query string) {
	reply(s, channelID, b.runSearch(query))
}

func (b *Bot) handleRecent(s *discordgo.Session, channelID string) {
	reply(s, channelID, b.runRecent())
}

func (b *Bot) handleReview(s *discordgo.Session, channelID, raw string) {
	// `!review title :: content :: tag1,tag2` — `::` separates fields.
	// Tags optional; missing parts are treated as empty.
	parts := strings.SplitN(raw, "::", 3)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	title := ""
	content := ""
	tags := ""
	if len(parts) > 0 {
		title = parts[0]
	}
	if len(parts) > 1 {
		content = parts[1]
	}
	if len(parts) > 2 {
		tags = parts[2]
	}
	reply(s, channelID, b.runReview(title, content, tags))
}

// runReview creates a new FSRS concept card via POST /api/learning/concepts.
// title and content are required; tags is a comma-separated optional list.
func (b *Bot) runReview(title, content, tagsRaw string) string {
	title = strings.TrimSpace(title)
	content = strings.TrimSpace(content)
	if title == "" || content == "" {
		return "Both title and content are required.\n" +
			"Usage (slash): /review title:<…> content:<…> tags:<a,b>\n" +
			"Usage (text):  !review <title> :: <content> :: <a,b>"
	}

	var tags []string
	for _, t := range strings.Split(tagsRaw, ",") {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			tags = append(tags, trimmed)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	payload := map[string]any{"title": title, "content": content}
	if len(tags) > 0 {
		payload["tags"] = tags
	}
	body, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.apiURL+"/api/learning/concepts", bytes.NewReader(body))
	if err != nil {
		return fmt.Sprintf("Build request failed: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", b.apiKey)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Sprintf("Save concept failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Sprintf("API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	tagSuffix := ""
	if len(tags) > 0 {
		tagSuffix = " | tags: " + strings.Join(tags, ", ")
	}
	return fmt.Sprintf("Concept saved — first review due now\n%s%s", title, tagSuffix)
}

// fetchURL is a package variable so a test can stub the network fetch
// ([F1213-45]); production always uses FetchURL.
var fetchURL = FetchURL

// hostOf returns only the hostname of raw ([F1213-45]): no userinfo, port,
// path or query string, all of which can carry a credential. A string that
// does not parse yields "" rather than the raw text, and so does a host that
// holds characters no host has ([F1214-11]): with the "?" missing, url.Parse
// folds "&token=…" into the hostname.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	h := u.Hostname()
	if !plausibleHost(h) {
		return ""
	}
	return h
}

// normalizeURLInput trims surrounding space from s and, when s is an http(s)
// URL, also drops Discord's preview-suppressing angle brackets and
// lower-cases the scheme. [F1214-11] "Https://…" and "<https://…>" are URLs;
// without this they take the text path, whose title is the input itself,
// query included. Lower-case matters beyond the check: saveKnowledge and the
// knowledge API accept only "http://" and "https://".
// [F1215-04] Characters that do not show are dropped only to decide whether s
// is a URL; any other text is returned as typed, less surrounding space,
// because some of them carry meaning (a flag's tag characters, a
// right-to-left mark, U+0600).
func normalizeURLInput(s string) string {
	s = strings.TrimSpace(s)
	t := trimIgnorable(s)
	if len(t) >= 2 && t[0] == '<' && t[len(t)-1] == '>' {
		if inner, ok := lowerHTTPScheme(trimIgnorable(t[1 : len(t)-1])); ok {
			return inner
		}
	}
	if out, ok := lowerHTTPScheme(t); ok {
		return out
	}
	return s
}

// trimIgnorable drops leading and trailing characters that do not show:
// space, control and format characters (Cc, Cf), other default-ignorable code
// points, variation selectors, the blank braille pattern U+2800 and the
// musical null notehead U+1D159.
// [F1215-03] [F1215-05] [F1215-06] Text copied from a page can carry them;
// TrimSpace leaves them, and a URL behind one takes the text path, which
// echoes the whole input, token included. Combining marks (Mn) are left
// alone: a URL can end in a decomposed accented letter, and dropping the mark
// changes the URL.
func trimIgnorable(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == 0x2800 || r == 0x1D159 ||
			unicode.In(r, unicode.Cc, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	})
}

// lowerHTTPScheme returns s with a leading "http://" or "https://", in any
// letter case, lower-cased, and whether s had one.
func lowerHTTPScheme(s string) (string, bool) {
	for _, p := range []string{"https://", "http://"} {
		if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
			return p + s[len(p):], true
		}
	}
	return s, false
}

func (b *Bot) runAnalyze(input string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	input = normalizeURLInput(input)

	var title, content string
	isURL := strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://")

	if isURL {
		var err error
		title, content, err = fetchURL(ctx, input)
		if err != nil {
			return fmt.Sprintf("Fetch failed: %v", err)
		}
		// [F1213-45] host and length only: the URL can carry userinfo or a token in
		// its query, and the title is external page text.
		slog.Info("fetched URL", "url_host", hostOf(input), "title_len", len(title), "content_len", len(content))
		if len(content) < 100 {
			return fmt.Sprintf("Fetch failed: extracted content too short (%d chars) — page may require login or is JS-rendered", len(content))
		}
	} else {
		title = truncate(input, 80)
		content = input
	}

	result, err := b.analyzer.Analyze(ctx, content)
	if err != nil {
		return fmt.Sprintf("Analysis failed: %v", err)
	}

	// Post-process: GitHub repo URLs with LV≥2 are forced to bookmark.
	if isURL {
		ApplyGitHubBookmarkRule(result, input)
	}

	if !result.WorthSaving {
		return fmt.Sprintf("[%d/5] Skipped\nReason: %s", result.LearningValue, result.SkipReason)
	}

	var stored strings.Builder
	stored.WriteString(result.Summary)
	if len(result.KeyConcepts) > 0 {
		fmt.Fprintf(&stored, "\n\nKey concepts: %s", strings.Join(result.KeyConcepts, ", "))
	}
	if isURL {
		fmt.Fprintf(&stored, "\n\nSource: %s", input)
	}

	if err := b.saveKnowledge(ctx, saveParams{
		Type: result.SuggestedType, Title: title, Content: stored.String(),
		URL: input, Tags: result.Tags, Source: "discord", LearningValue: result.LearningValue,
	}); err != nil {
		var dupErr *errDuplicate
		if errors.As(err, &dupErr) {
			return fmt.Sprintf("Already saved similar content: %s", dupErr.message)
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return fmt.Sprintf("Analysis done but save failed: %s", urlErr.Err)
		}
		return fmt.Sprintf("Analysis done but save failed: %v", err)
	}

	var msg strings.Builder
	fmt.Fprintf(&msg, "[%d/5] %s\n", result.LearningValue, title)
	fmt.Fprintf(&msg, "Summary: %s\n", result.Summary)
	if len(result.KeyConcepts) > 0 {
		fmt.Fprintf(&msg, "Concepts: %s\n", strings.Join(result.KeyConcepts, ", "))
	}
	fmt.Fprintf(&msg, "Saved — type: %s | tags: %s", result.SuggestedType, strings.Join(result.Tags, ", "))
	return msg.String()
}

// runSaveAnyway bypasses the analyzer and saves the input directly as a
// bookmark with LearningValue=0 (null equivalent). Intended for cases where
// the analyzer would skip something the user explicitly wants to keep.
func (b *Bot) runSaveAnyway(input string) string {
	input = normalizeURLInput(input)
	if input == "" {
		return "Please provide a URL or text to save."
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	title := truncate(input, 80)
	content := input
	rawURL := ""
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		rawURL = input
		// [F1214-11] The title is the reply's second line and the saved title:
		// scheme and host only, never the URL's userinfo, path or query.
		title = displayURL(input)
	}

	if err := b.saveKnowledge(ctx, saveParams{
		Type: typeBookmark, Title: title, Content: content,
		URL: rawURL, Source: "discord", LearningValue: 0,
	}); err != nil {
		var dupErr *errDuplicate
		if errors.As(err, &dupErr) {
			return fmt.Sprintf("Already saved: %s", dupErr.message)
		}
		return fmt.Sprintf("Save failed: %v", err)
	}
	return fmt.Sprintf("Saved as bookmark (analysis skipped)\n%s", title)
}

func (b *Bot) runNote(text string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	title := truncate(text, 80)
	if err := b.saveKnowledge(ctx, saveParams{
		Type: "til", Title: title, Content: text, Source: "discord", LearningValue: 3,
	}); err != nil {
		return fmt.Sprintf("Save failed: %v", err)
	}
	return fmt.Sprintf("Saved to knowledge base\nType: til | Source: discord\n\n%s", title)
}

func (b *Bot) runSearch(query string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/knowledge/search?q=%s&limit=3", b.apiURL, url.QueryEscape(query)), nil)
	if err != nil {
		return fmt.Sprintf("Build request failed: %v", err)
	}
	req.Header.Set("X-API-Key", b.apiKey)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Sprintf("Search failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var items []struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if err := json.Unmarshal(body, &items); err != nil || len(items) == 0 {
		return "No results found."
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Results for \"%s\":\n", query)
	for i, item := range items {
		fmt.Fprintf(&out, "\n%d. %s\n   %s", i+1, item.Title, truncate(item.Content, 120))
	}
	return out.String()
}

func (b *Bot) runRecent() string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/knowledge?limit=5", b.apiURL), nil)
	if err != nil {
		return fmt.Sprintf("Build request failed: %v", err)
	}
	req.Header.Set("X-API-Key", b.apiKey)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Sprintf("Request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var items []struct {
		Title     string `json:"title"`
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if err := json.Unmarshal(body, &items); err != nil || len(items) == 0 {
		return "No items found."
	}

	var out strings.Builder
	out.WriteString("Recent knowledge:\n")
	for i, item := range items {
		t, _ := time.Parse(time.RFC3339, item.CreatedAt)
		fmt.Fprintf(&out, "\n%d. [%s] %s (%s)", i+1, item.Type, item.Title, t.Format("01/02"))
	}
	return out.String()
}

type saveParams struct {
	Type          string
	Title         string
	Content       string
	URL           string
	Tags          []string
	Source        string
	LearningValue int
}

// errDuplicate is a sentinel used by saveKnowledge to signal a 409 Conflict response.
type errDuplicate struct{ message string }

func (e *errDuplicate) Error() string { return e.message }

func (b *Bot) saveKnowledge(ctx context.Context, p saveParams) error {
	payload := map[string]any{
		"type":           p.Type,
		"title":          p.Title,
		"content":        p.Content,
		"tags":           p.Tags,
		"source":         p.Source,
		"learning_value": p.LearningValue,
	}
	if strings.HasPrefix(p.URL, "http://") || strings.HasPrefix(p.URL, "https://") {
		payload["url"] = p.URL
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.apiURL+"/api/knowledge", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build save request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", b.apiKey)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("save knowledge: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))

	if resp.StatusCode == http.StatusConflict {
		// Extract the error message from the API response.
		var apiResp struct {
			Error string `json:"error"`
		}
		msg := "already saved similar content"
		if jsonErr := json.Unmarshal(raw, &apiResp); jsonErr == nil && apiResp.Error != "" {
			msg = apiResp.Error
		}
		return &errDuplicate{message: msg}
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("api error %d: %s", resp.StatusCode, raw)
	}
	return nil
}

func reply(s *discordgo.Session, channelID, msg string) {
	if _, err := s.ChannelMessageSend(channelID, msg); err != nil {
		slog.Warn("discord send failed", "err", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

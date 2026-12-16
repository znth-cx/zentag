package adscrub

import "regexp"

// Kind says why a pattern is not plot text; the advertisement rule decides the severity per kind.
type Kind string

const (
	// KindPersonal: ripper/uploader credits, release-group and tracker tags, URLs, contact handles.
	// RULES §6 lists "personal advertisements in metadata" as trumpable.
	KindPersonal Kind = "personal"
	// KindPromo: retail or publisher promotion that does not describe the plot. RULES §4 (desc)
	// only recommends removing it, so a remaining hit is weaker evidence than KindPersonal.
	KindPromo Kind = "promo"
)

// Scope is how much text a hit removes.
type Scope int

const (
	// ScopeSentence removes the whole sentence that contains the hit.
	ScopeSentence Scope = iota
	// ScopeMatch removes only the matched text, e.g. a "[Ripped by X]" tag inside a title.
	ScopeMatch
)

// Pattern is one row of the ad table. Sentence-scope regexps run on one sentence at a time,
// so ^ and $ anchor to the sentence. Match-scope regexps run on the whole text and must not
// cross a newline.
type Pattern struct {
	ID    string
	Kind  Kind
	Scope Scope
	Re    *regexp.Regexp
	// Reject, when set, vetoes a hit whose matched text it matches (plot phrases that share a trigger).
	Reject *regexp.Regexp
}

// tld lists the endings that make a bare word.word look like a web address in promo context.
const tld = `(?:com|net|org|co\.uk|io|de|fr|nl|info|me|tv|ru|to|cc|xyz|se|ws|biz)`

// creditVerb starts a ripper/uploader credit line.
const creditVerb = `(?:ripped|encoded|re-?encoded|uploaded|tagged|re-?tagged|converted|rip|upload|encode)`

// creditPrefix is a credit line up to its "by"/"for": "Ripped", "Encoded & tagged", "Ripped from CD".
const creditPrefix = `(?i)^[\s\[\(\{<*~"'“-]*` + creditVerb + `(?:\s*(?:,|and|&|/|\+)\s*` + creditVerb + `)*(?:\s+(?:from|with|using)\s+[^\s,;]+)?\s+`

// trackers are site names that never appear in a publisher's synopsis.
const trackers = `(?:audiobookbay|audiobook\s+bay|myanonamouse|rutracker|thepiratebay|the\s+pirate\s+bay|rarbg|1337x|audioz|tokybook|audiobooks\.cloud)`

// Patterns is the ad table, matched in order. Match-scope rows run first and their hits are
// masked before sentence-scope rows run, so "Dune [AudioBookBay]" keeps "Dune".
var Patterns = []Pattern{
	{
		// "[Ripped by X]", "{www.site.com}", "(ABB)", "[MAM]": tags appended to titles or comments.
		ID: "bracket_tag", Kind: KindPersonal, Scope: ScopeMatch,
		Re: regexp.MustCompile(`(?i)[\[\(\{<]\s*(?:` + creditVerb + `\s+(?:by|for)\s+[^\]\)\}>\n]+|(?:https?://|www\.)[^\]\)\}>\s]+|[a-z0-9-]+\.` + tld + `|abb|mam|tpb|rarbg|torrent|scene(?:\s+release)?|` + trackers + `)\s*[\]\)\}>]`),
	},
	{
		// "Ripped by XYZ", "Encoded & tagged by Foo for Bar": a short credit sentence. Long or
		// comma-separated sentences are plot ("Converted by missionaries, he ..."), and so is an
		// article or pronoun after "by" ("Ripped by the wind.").
		ID: "ripper_credit", Kind: KindPersonal, Scope: ScopeSentence,
		Re:     regexp.MustCompile(creditPrefix + `(?:by|for)\s+[^\s,;]+(?:\s+[^\s,;]+){0,5}$`),
		Reject: regexp.MustCompile(creditPrefix + `(?:by|for)\s+(?:the|a|an|his|her|their|its|my|our|your|all|everyone|everybody|many|some|both|those|these|this|that|him|them|me|us|you|one|no|none|each|every|hand|fate|time|accident|mistake)\b`),
	},
	{
		ID: "tracker_site", Kind: KindPersonal, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b` + trackers + `\b`),
	},
	{
		ID: "url", Kind: KindPersonal, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"]+`),
	},
	{
		ID: "email", Kind: KindPersonal, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b[a-z0-9._%+-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`),
	},
	{
		// "Follow me on Instagram", "Join our Discord", "Subscribe to my channel".
		ID: "social", Kind: KindPersonal, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:follow|find|like|join|subscribe\s+to|support|add)\s+(?:me|us|my|our)\b[^.!?\n]{0,40}?\b(?:twitter|instagram|facebook|tiktok|youtube|discord|patreon|telegram|reddit|mastodon|bluesky|substack|twitch|newsletter|mailing\s+list|channel)\b|\blike\s+and\s+subscribe\b`),
	},
	{
		ID: "donation", Kind: KindPersonal, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:patreon\.com|ko-?fi(?:\.com)?|buy\s+me\s+a\s+coffee|buymeacoffee|paypal\.me|(?:on|my|our)\s+patreon)\b`),
	},
	{
		// "Visit our website", "Visit us at ...", "visit penguin.co.uk"; not "visit his grandmother"
		// or "visit the site of the battle".
		ID: "visit_site", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\bvisit\s+(?:us\s+(?:at|on|online)\b|(?:our|my|the\s+author'?s?|the\s+publisher'?s?)\s+(?:official\s+)?(?:web\s*site|site|homepage|home\s+page|blog|store|shop|channel|page|patreon|discord)\b|the\s+(?:official\s+)?web\s*site\b|[a-z0-9-]+\.` + tld + `\b)`),
	},
	{
		ID: "go_to_domain", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:(?:go|head(?:\s+over)?|come)\s+to|available\s+(?:at|on)|find\s+(?:us|me|more|out\s+more)\s+(?:at|on))\s+[a-z0-9-]+\.` + tld + `\b`),
	},
	{
		// Sentence-initial "Listen to ..." aimed at the buyer; "Listen to me, Harry" has no product word.
		ID: "listen_cta", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)^[*\s"'“-]*(?:please\s+|be\s+sure\s+to\s+)?(?:listen|tune\s+in)\b[^.!?\n]*\b(?:audiobooks?|audible|podcasts?|sample|preview|episodes?|free|titles|app|the\s+(?:rest\s+of\s+the|whole|entire|complete|full)\s+(?:series|collection|trilogy|saga))\b`),
	},
	{
		// "Available now on Audible", "only on Audible"; Audible is case-sensitive so "barely audible" never hits.
		ID: "audible_cta", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i:\b(?:available|listen(?:ing)?|only|exclusively|free)\s+(?:now\s+)?(?:on|at|from|with|in)\s+(?:the\s+)?)Audible\b`),
	},
	{
		// "*Download the accompanying PDF from your Library.", "Free download at ...".
		ID: "download_cta", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)^[*\s"'“-]*(?:please\s+|you\s+can\s+|be\s+sure\s+to\s+)?download\b[^.!?\n]*\b(?:pdf|audiobooks?|app|free|companion|accompanying|bonus|e-?books?|reference\s+(?:guide|material)|supplement(?:al|ary)?|workbook|worksheets?|library)\b|\b(?:free\s+download|download\s+(?:link|now|here|for\s+free|it\s+free|today))\b`),
	},
	{
		// Audible's "the accompanying PDF will be available in your Library" boilerplate.
		ID: "accompanying_pdf", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\baccompanying\s+(?:pdf|reference\s+material|materials?)\b[^.!?\n]*\b(?:library|download|available)\b`),
	},
	{
		ID: "brought_to_you", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)^[*\s"'“-]*(?:this\s+(?:audiobook|title|book|recording|production|program(?:me)?)\s+(?:is\s+)?)?brought\s+to\s+you\s+by\b`),
	},
	{
		// Film/TV tie-in banners; "she was now a film student" needs the adjective to hit.
		ID: "screen_tie_in", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:now|soon\s+to\s+be)\s+(?:an?\s+)?(?:major\s+)?motion\s+picture\b|\bnow\s+an?\s+(?:major|hit|award-winning|original)\s+(?:film|movie|(?:tv\s+|television\s+)?series)\b|\bnow\s+an?\s+(?:netflix|hbo|amazon|prime\s+video|apple\s+tv\+?|disney\+?|hulu)\s+(?:original\s+)?(?:series|show|film|movie)\b|\bnow\s+(?:playing|streaming|showing)\b[^.!?\n]*\b(?:theaters|theatres|cinemas|netflix|hbo|hulu|prime\s+video|disney\+?|apple\s+tv)\b|\bcoming\s+soon\s+to\s+(?:netflix|hbo|hulu|prime\s+video|disney\+?|apple\s+tv|theaters|theatres|cinemas)\b`),
	},
	{
		ID: "call_to_action", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:start\s+(?:your|a)\s+free\s+trial|click\s+(?:here|the\s+link)|(?:promo|discount|coupon)\s+code|buy\s+(?:it\s+)?now|order\s+(?:your\s+copy\s+)?(?:now|today)|available\s+wherever\s+(?:books|audiobooks)\s+are\s+sold|get\s+(?:your\s+)?(?:free|bonus)\s+(?:audiobook|e-?book|gift|copy|chapter|download)s?|sign\s+up\s+for\s+(?:my|our|the\s+author'?s?)\s+(?:free\s+)?(?:newsletter|mailing\s+list|readers?'?\s+(?:club|group|list)))\b`),
	},
	{
		ID: "review_request", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\b(?:rate\s+and\s+review|leave\s+(?:a|an\s+honest|us\s+a|me\s+a)\s+(?:review|rating)|if\s+you\s+(?:enjoyed|liked|loved)\s+this\s+(?:audiobook|book|title|recording|listen))\b`),
	},
	{
		ID: "check_out_more", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)\bcheck\s+out\s+(?:(?:my|our|more|other|the\s+rest\s+of\s+(?:the|my|our)|the\s+other)\s+)+(?:audiobooks?|books|titles|website|channel|podcasts?|series|works|releases)\b`),
	},
	{
		ID: "also_available", Kind: KindPromo, Scope: ScopeSentence,
		Re: regexp.MustCompile(`(?i)^[*\s"'“-]*(?:also\s+available(?:\s+(?:from|on|in|now))?\s*[:\-–]|more\s+(?:titles|audiobooks)\s+(?:from|by)\b|other\s+(?:titles|audiobooks)\s+(?:from|by|in\s+(?:this|the)\s+series)\b)`),
	},
}

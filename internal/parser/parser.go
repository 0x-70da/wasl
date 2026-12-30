// Package parser extracts structured payment information from InstaPay
// notification text. All shipped fixtures are synthetic until real samples
// are supplied in Phase 0; this parser makes no real-format claim.
package parser

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/0x-70da/wasl/internal/model"
)

// Result is the outcome of parsing a notification.
type Result struct {
	Status string // parsed | unparsed | ignored_direction
	Parsed model.ParseResult
}

const maxAmountPiastres int64 = 1_000_000_000_000 // 10 billion EGP sanity bound

var (
	reCurrencyEGP = regexp.MustCompile(`(?i)(?:\bEGP\b|\bL\.?E\.?\b|ج\.?\s*م|جنيه(?:ات)?(?:\s+مصري)?)`)
	reCurrencyUSD = regexp.MustCompile(`(?i)\b(USD|SAR|AED|EUR|GBP)\b`)
	reDigits      = regexp.MustCompile(`[0-9](?:[0-9.,]*[0-9])?`)
	reThousands   = regexp.MustCompile(`^[0-9]{1,3}(?:,[0-9]{3})+$`)
	reCueFrom     = regexp.MustCompile(`(?i)\bfrom\b|(?:^|\s)من\s+\S`)
	reCueTo       = regexp.MustCompile(`(?i)\bto\b|(?:^|\s)إلى\s+\S`)
	reAmountWord  = regexp.MustCompile(`(?i)(?:amount|مبلغ|قيمة)\s*$`)

	reCredit = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:you received|received|credited|incoming (?:transfer|payment)|deposited|money from|payment from|transfer(?:red)? from)\b`),
		regexp.MustCompile(`(?:استلمت|تم استلام|وصلتك|وصلني|إيداع|تم إيداع|تحويل وارد|دخل حسابك|إليك)`),
	}
	reDebit = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:you sent|sent|debited|withdrawn|paid to|payment to|transfer(?:red)? to)\b`),
		regexp.MustCompile(`(?:تم إرسال|أرسلت|ارسلت|خصم|سحب|دفع لـ|تم تحويل .* إلى|حولت إلى|حوّلت إلى)`),
	}

	reSenderPrefixEN = regexp.MustCompile(`(?i)\b(?:from|sender(?:\s+name)?)\s*:?\s*["']?`)
	reSenderPrefixAR = regexp.MustCompile(`(?:^|\s)(?:من|المُرسل|المرسل|مرسل)\s*:?\s*["']?`)
	reSenderStop     = regexp.MustCompile(`(?i)(?:\s+(?:to|ref(?:erence)?|code|tag|EGP|L\.?E\.?|USD)\b)|(?:\s+(?:إلى|المرجع|كود|الرمز|التاغ|ج\.?\s*م|جنيه))|[.,;،؛\n]`)

	reRefEN  = regexp.MustCompile(`(?i)\b(?:ref(?:erence)?|code|tag|memo)\s*(?:no\.?|number|#)?\s*[:\-]?\s*#?([A-Za-z0-9][A-Za-z0-9_\-]{2,31})`)
	reRefAR  = regexp.MustCompile(`(?:رقم المرجع|المرجع|م المرجع|كود|الرمز|التاغ|تاغ)\s*:?\s*#?([A-Za-z0-9_\-]{2,31})`)
	reRefTag = regexp.MustCompile(`(?i)\b(WSL[-_]?[A-Z0-9]{2,16}|#[A-Z0-9]{3,16})\b`)
)

// Parse extracts direction, amount, currency, sender hint and reference
// candidate from notification text. Unparseable text is reported with status
// "unparsed"; debit notifications with status "ignored_direction".
func Parse(text string) Result {
	text = normalizeText(text)
	if strings.TrimSpace(text) == "" {
		return Result{Status: model.ParseStatusUnparsed}
	}

	direction := detectDirection(text)
	if direction == model.DirectionDebit {
		return Result{
			Status: model.ParseStatusIgnoredDirection,
			Parsed: model.ParseResult{Direction: model.DirectionDebit, Currency: detectCurrency(text)},
		}
	}
	if direction == "" {
		return Result{Status: model.ParseStatusUnparsed}
	}

	currency := detectCurrency(text)
	amount, ok := extractAmount(text)
	if !ok {
		return Result{Status: model.ParseStatusUnparsed}
	}

	return Result{
		Status: model.ParseStatusParsed,
		Parsed: model.ParseResult{
			Direction:          direction,
			Amount:             amount,
			Currency:           currency,
			SenderHint:         extractSender(text),
			ReferenceCandidate: extractReference(text),
		},
	}
}

// NormalizeSender canonicalizes a sender hint or phone number for sender
// binding and resemblance checks.
func NormalizeSender(s string) string {
	s = normalizeText(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteByte(' ')
		}
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	compact := strings.ReplaceAll(clean, " ", "")
	// Normalize common Egyptian mobile phone prefixes to 10-digit local form.
	if allDigits(compact) {
		switch {
		case strings.HasPrefix(compact, "0020"):
			compact = compact[4:]
		case strings.HasPrefix(compact, "20") && (len(compact) == 12 || len(compact) == 13):
			compact = compact[2:]
		}
		if len(compact) == 11 && strings.HasPrefix(compact, "0") {
			compact = compact[1:]
		}
		return compact
	}
	return clean
}

// NormalizeReference canonicalizes a provider reference or tag candidate.
func NormalizeReference(s string) string {
	s = normalizeText(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return b.String()
}

func normalizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '٠' && r <= '٩': // Arabic-Indic digits
			b.WriteRune('0' + r - '٠')
		case r >= '۰' && r <= '۹': // Extended Arabic-Indic digits
			b.WriteRune('0' + r - '۰')
		case r == '٫': // Arabic decimal separator
			b.WriteByte('.')
		case r == '٬' || r == '،': // Arabic thousands separator / comma
			b.WriteByte(',')
		case r == '\u00a0' || r == '\u200f' || r == '\u200e' || r == '\u202f' || r == '\ufeff':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func detectCurrency(text string) string {
	if reCurrencyEGP.MatchString(text) {
		return model.CurrencyEGP
	}
	if m := reCurrencyUSD.FindStringSubmatch(text); len(m) > 1 {
		return strings.ToUpper(m[1])
	}
	return ""
}

func detectDirection(text string) string {
	credit, debit := 0, 0
	for _, re := range reCredit {
		if re.MatchString(text) {
			credit += 2
		}
	}
	for _, re := range reDebit {
		if re.MatchString(text) {
			debit += 2
		}
	}
	// Explicit "from" / "إلى" cues help disambiguate short messages.
	if reCueFrom.MatchString(text) {
		credit++
	}
	if reCueTo.MatchString(text) {
		debit++
	}
	if credit > debit {
		return model.DirectionCredit
	}
	if debit > credit {
		return model.DirectionDebit
	}
	return ""
}

func extractAmount(text string) (int64, bool) {
	locs := reDigits.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return 0, false
	}
	bestScore := -1 << 30
	var best int64
	found := false
	for _, loc := range locs {
		tok := stripInnerSpaces(text[loc[0]:loc[1]])
		amount, ok := parseAmountToken(tok)
		if !ok {
			continue
		}
		score := scoreAmountToken(text, loc[0], loc[1], tok)
		if !found || score > bestScore {
			bestScore, best, found = score, amount, true
		}
	}
	return best, found
}

func stripInnerSpaces(s string) string {
	return strings.ReplaceAll(s, " ", "")
}

// parseAmountToken converts a normalized numeric token (pounds) into piasters.
func parseAmountToken(tok string) (int64, bool) {
	tok = strings.Trim(tok, ".,")
	if tok == "" {
		return 0, false
	}
	hasDot := strings.Contains(tok, ".")
	hasComma := strings.Contains(tok, ",")

	var whole, frac string
	switch {
	case hasDot && hasComma:
		idx := strings.LastIndexAny(tok, ".,")
		whole, frac = tok[:idx], tok[idx+1:]
		if len(frac) > 2 || !validGroups(whole) || !allDigits(frac) {
			return 0, false
		}
		whole = strings.ReplaceAll(whole, ",", "")
	case hasDot:
		if reThousands.MatchString(tok) {
			whole = strings.ReplaceAll(tok, ",", "")
		} else {
			parts := strings.Split(tok, ".")
			if len(parts) != 2 || len(parts[1]) > 2 || !allDigits(parts[0]) || !allDigits(parts[1]) {
				return 0, false
			}
			whole, frac = parts[0], parts[1]
		}
	case hasComma:
		if reThousands.MatchString(tok) {
			whole = strings.ReplaceAll(tok, ",", "")
		} else {
			parts := strings.Split(tok, ",")
			if len(parts) != 2 || len(parts[1]) > 2 || !allDigits(parts[0]) || !allDigits(parts[1]) {
				return 0, false
			}
			whole, frac = parts[0], parts[1]
		}
	default:
		if !allDigits(tok) {
			return 0, false
		}
		whole = tok
	}
	if !allDigits(whole) || whole == "" {
		return 0, false
	}
	pounds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, false
	}
	if pounds > maxAmountPiastres/100 {
		return 0, false
	}
	var piasters int64
	if frac != "" {
		piasters, err = strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return 0, false
		}
		if len(frac) == 1 {
			piasters *= 10
		}
	}
	total := pounds*100 + piasters
	return total, total > 0
}

func validGroups(s string) bool {
	if s == "" {
		return false
	}
	parts := strings.Split(s, ",")
	for i, p := range parts {
		if !allDigits(p) {
			return false
		}
		if i > 0 && len(p) != 3 {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func scoreAmountToken(text string, start, end int, tok string) int {
	score := 0
	before := ""
	if start > 12 {
		before = text[start-12 : start]
	}
	after := ""
	if end+12 <= len(text) {
		after = text[end : end+12]
	} else {
		after = text[end:]
	}
	if reCurrencyEGP.MatchString(after) || reCurrencyUSD.MatchString(after) {
		score += 10
	}
	if reCurrencyEGP.MatchString(before) || reCurrencyUSD.MatchString(before) {
		score += 8
	}
	if reAmountWord.MatchString(before) {
		score += 5
	}
	if strings.ContainsAny(tok, ".,") && !reThousands.MatchString(tok) {
		score += 3
	}
	// Phone numbers and long pure digit strings are unlikely amounts.
	plain := strings.NewReplacer(".", "", ",", "").Replace(tok)
	if len(plain) >= 10 && !strings.ContainsAny(tok, ".,") {
		score -= 8
	}
	return score
}

func extractSender(text string) string {
	for _, re := range []*regexp.Regexp{reSenderPrefixEN, reSenderPrefixAR} {
		loc := re.FindStringIndex(text)
		if loc == nil {
			continue
		}
		rest := text[loc[1]:]
		if stop := reSenderStop.FindStringIndex(rest); stop != nil {
			rest = rest[:stop[0]]
		}
		s := strings.Trim(strings.TrimSpace(rest), `"' -:،`)
		if s != "" && len([]rune(s)) <= 80 {
			return s
		}
	}
	return ""
}

func extractReference(text string) string {
	for _, re := range []*regexp.Regexp{reRefEN, reRefAR, reRefTag} {
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			s := strings.Trim(m[1], "-_# ")
			if s != "" {
				return s
			}
		}
	}
	return ""
}

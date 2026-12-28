package web

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/signals"
)

// plainReasons says in one short sentence why a rule wants an order. The
// rule's own reason, with its figures, is under Learn more on the same card.
// Every signal and ranking rule is here for each kind of order it can make;
// stop rules are not, because a protective sell never waits for approval.
var plainReasons = map[string]map[signals.Kind]string{
	config.RuleBuyAndHold: {
		signals.KindBuy:  "It's on this strategy's list, and the strategy doesn't own it yet.",
		signals.KindSell: "It's no longer on this strategy's list.",
	},
	config.RuleMovingAverageCross: {
		signals.KindBuy:  "Its recent average price has risen above its longer-term average.",
		signals.KindSell: "Its recent average price has fallen below its longer-term average.",
	},
	config.RuleBreakout: {
		signals.KindBuy:  "It closed above its recent high.",
		signals.KindSell: "It closed below its recent low.",
	},
	config.RulePullback: {
		signals.KindBuy:  "It has dipped from its recent high, but it's still above its longer-term average.",
		signals.KindSell: "It closed below its longer-term average.",
	},
	config.RuleMomentumRanking: {
		signals.KindBuy:  "It's now one of this strategy's strongest performers.",
		signals.KindTrim: "It's no longer one of this strategy's strongest performers.",
		signals.KindSell: "It has fallen well down this strategy's ranking.",
	},
	config.RuleTrendBlend: {
		signals.KindBuy:  "This strategy holds less of it than its price trends and swings call for.",
		signals.KindTrim: "This strategy holds more of it than its price trends and swings call for.",
		signals.KindSell: "Almost none of its price trends point up, or it's no longer on this strategy's list.",
	},
	config.RuleOvernightHold: {
		signals.KindBuy:  "It's time for this strategy's overnight buy.",
		signals.KindSell: "It's time to sell what this strategy bought to hold overnight.",
	},
}

// rulePrefix is the rule type a signal's reason starts with.
var rulePrefix = regexp.MustCompile(`^([a-z_]+): `)

// plainWhy is the one sentence a card shows for an order: the plain words for
// its rule, or the first part of the reason itself when there are none.
func plainWhy(kind signals.Kind, reason string) string {
	if kind == signals.KindAdd {
		kind = signals.KindBuy // the same rule event, for a stock already held
	}
	if m := rulePrefix.FindStringSubmatch(reason); m != nil {
		if s := plainReasons[m[1]][kind]; s != "" {
			return s
		}
		reason = reason[len(m[0]):]
	}
	first, _, _ := strings.Cut(reason, "; ")
	if first == "" {
		return ""
	}
	return strings.TrimSuffix(capital(first), ".") + "."
}

// The parts of a stored reason that proposal and the sizing rules write,
// which reasonParts puts in plain words.
var (
	sharePart = regexp.MustCompile(`^([\d.]+) \((\S+) of ([\d.]+)\) at ([\d.]+) a share buys (.+)$`)
	fixedPart = regexp.MustCompile(`^([\d.]+) at ([\d.]+) a share buys (.+)$`)
	gapPart   = regexp.MustCompile(`^closing the gap of ([\d.]+) at ([\d.]+) a share (buys|sells) (.+)$`)
	limitPart = regexp.MustCompile(`^limit ([\d.]+) is (the close|the run price) of ([\d.]+) (plus|less) (\S+)$`)
	stopPart  = regexp.MustCompile(`^initial stop ([\d.]+)$`)
)

// reasonParts splits a stored reason into its steps, one to a line, in plain
// words: the rule's own reason, how the order was sized, its limit and its
// first stop. A part it does not know is shown as it was stored.
func reasonParts(reason string) []string {
	usd := func(text string) string { return withSeparators(text, "$") }
	var out []string
	for _, part := range strings.Split(reason, "; ") {
		if m := rulePrefix.FindStringSubmatch(part); m != nil {
			part = strings.ReplaceAll(m[1], "_", " ") + ": " + part[len(m[0]):]
		} else if m := sharePart.FindStringSubmatch(part); m != nil {
			part = m[2] + " of the strategy's " + usd(m[3]) + " is " + usd(m[1]) + ", which buys " + m[5] + " at " + usd(m[4]) + " each"
		} else if m := fixedPart.FindStringSubmatch(part); m != nil {
			part = usd(m[1]) + " buys " + m[3] + " at " + usd(m[2]) + " each"
		} else if m := gapPart.FindStringSubmatch(part); m != nil {
			part = "to reach that it " + m[3] + " " + m[4] + " at " + usd(m[2]) + " each, " + usd(m[1]) + " worth"
		} else if m := limitPart.FindStringSubmatch(part); m != nil {
			part = "the limit of " + usd(m[1]) + " is " + m[2] + ", " + usd(m[3]) + ", " + m[4] + " " + m[5]
		} else if m := stopPart.FindStringSubmatch(part); m != nil {
			part = "once bought, its stop starts at " + usd(m[1])
		}
		out = append(out, capital(part))
	}
	return out
}

// capital writes text with its first letter in upper case.
func capital(text string) string {
	r, n := utf8.DecodeRuneInString(text)
	if n == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + text[n:]
}

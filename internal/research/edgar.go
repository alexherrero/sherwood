package research

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
)

// The SEC's addresses.
const (
	// EDGARBaseURL serves the XBRL company-facts API.
	EDGARBaseURL = "https://data.sec.gov"
	// EDGARTickersURL lists every ticker with its company's key.
	EDGARTickersURL = "https://www.sec.gov/files/company_tickers.json"
)

// EDGARMinInterval is the least time between two SEC requests: the SEC
// asks for at most 10 a second, and this keeps well inside it.
const EDGARMinInterval = 250 * time.Millisecond

// maxFactsBody bounds a company-facts response; the largest companies'
// run to tens of megabytes.
const maxFactsBody = 96 << 20

// Errors from the SEC client.
var (
	// ErrNotCovered means the SEC has no facts for the stock: it is not a
	// listed US filer, such as an ETF, a fund or a foreign company.
	ErrNotCovered = errors.New("research: the SEC has no figures for the stock")
	// ErrBadResponse means the SEC answered with something this package
	// does not read.
	ErrBadResponse = errors.New("research: unexpected response from the SEC")
	// ErrNoContact means research.sec_contact is not set.
	ErrNoContact = errors.New("research: research.sec_contact is not set, so sherwood fetches no SEC figures")
)

// Company is a listed company the SEC knows.
type Company struct {
	CIK  int64
	Name string
}

// EDGAR is the SEC client.
type EDGAR struct {
	// Contact is research.sec_contact, sent as the User-Agent.
	Contact string
	// BaseURL and TickersURL default to the SEC's; tests point them at a
	// local server.
	BaseURL, TickersURL string
	// Client defaults to a client with a two-minute timeout.
	Client *http.Client
	// MinInterval is the least time between requests; zero means
	// EDGARMinInterval.
	MinInterval time.Duration
	// Clock times the spacing; nil means clock.Real.
	Clock clock.Clock

	mu   sync.Mutex
	last time.Time
}

// Companies fetches the SEC's list of tickers, keyed by sherwood's form of
// each symbol (a share class written with a dot, as BRK.B).
func (e *EDGAR) Companies(ctx context.Context) (map[string]Company, error) {
	u := e.TickersURL
	if u == "" {
		u = EDGARTickersURL
	}
	status, body, err := e.get(ctx, u, 8<<20)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("research: the SEC's ticker list answered HTTP status %d", status)
	}
	return ParseTickers(body)
}

// ParseTickers reads the SEC's company_tickers.json: an object of entries
// with cik_str, ticker and title. A ticker listed twice keeps its first
// entry by key order.
func ParseTickers(body []byte) (map[string]Company, error) {
	var raw map[string]struct {
		CIK    json.Number `json:"cik_str"`
		Ticker string      `json:"ticker"`
		Title  string      `json:"title"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%w: the ticker list is not a JSON object", ErrBadResponse)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		ai, _ := strconv.Atoi(a)
		bi, _ := strconv.Atoi(b)
		return cmp.Or(cmp.Compare(ai, bi), cmp.Compare(a, b))
	})
	out := make(map[string]Company, len(raw))
	for _, k := range keys {
		r := raw[k]
		cik, err := strconv.ParseInt(r.CIK.String(), 10, 64)
		if err != nil || cik <= 0 || cik > 9999999999 {
			continue
		}
		sym := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(r.Ticker)), "-", ".")
		if _, seen := out[sym]; seen || sym == "" {
			continue
		}
		name := r.Title
		if len(name) > 200 {
			name = name[:200]
		}
		out[sym] = Company{CIK: cik, Name: name}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: the ticker list is empty", ErrBadResponse)
	}
	return out, nil
}

// CompanyFacts fetches one company's facts and keeps the ones sherwood
// reads. A company the SEC has no facts for gives ErrNotCovered.
func (e *EDGAR) CompanyFacts(ctx context.Context, cik int64) ([]Fact, error) {
	base := e.BaseURL
	if base == "" {
		base = EDGARBaseURL
	}
	u := fmt.Sprintf("%s/api/xbrl/companyfacts/CIK%010d.json", strings.TrimRight(base, "/"), cik)
	status, body, err := e.get(ctx, u, maxFactsBody)
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound:
		return nil, ErrNotCovered
	case status != http.StatusOK:
		return nil, fmt.Errorf("research: the SEC answered HTTP status %d for company %d", status, cik)
	}
	return ParseCompanyFacts(body)
}

// get sends one GET with the contact as the User-Agent, spaced from the
// last. Its errors never carry the contact or the URL.
func (e *EDGAR) get(ctx context.Context, u string, limit int64) (int, []byte, error) {
	if err := config.CheckSECContact(e.Contact); err != nil || e.Contact == "" {
		return 0, nil, ErrNoContact
	}
	if err := e.wait(ctx); err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, errors.New("research: building the SEC request failed")
	}
	req.Header.Set("User-Agent", e.Contact)
	req.Header.Set("Accept", "application/json")
	c := e.Client
	if c == nil {
		c = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := c.Do(req) //nolint:gosec // the URL is a configured base and a numeric company key
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		var ue *url.Error
		if errors.As(err, &ue) && ue.Timeout() {
			return 0, nil, errors.New("research: the SEC request timed out")
		}
		return 0, nil, errors.New("research: the SEC request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, errors.New("research: reading the SEC's answer failed")
	}
	if int64(len(body)) > limit {
		return 0, nil, fmt.Errorf("%w: the answer is larger than %d bytes", ErrBadResponse, limit)
	}
	return resp.StatusCode, body, nil
}

func (e *EDGAR) wait(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.Clock
	if c == nil {
		c = clock.Real{}
	}
	gap := e.MinInterval
	if gap <= 0 {
		gap = EDGARMinInterval
	}
	if !e.last.IsZero() {
		if d := gap - c.Now().Sub(e.last); d > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-c.After(d):
			}
		}
	}
	e.last = c.Now()
	return nil
}

// Fact is one value from a company's filings.
type Fact struct {
	// Concept is taxonomy:name, such as us-gaap:NetIncomeLoss.
	Concept string
	// Unit is USD, USD/shares or shares.
	Unit string
	// Start is zero for a balance-sheet value, a value at End.
	Start, End time.Time
	Value      decimal.Decimal
	// Form is the form the value was first filed in, such as 10-K.
	Form string
	// Filed is the date it was filed.
	Filed time.Time
}

// Instant reports whether the fact is a value at a date rather than over a
// period.
func (f Fact) Instant() bool { return f.Start.IsZero() }

// forms are the filings whose facts are kept: annual and quarterly reports
// and their amendments.
var forms = []string{"10-K", "10-K/A", "10-Q", "10-Q/A", "10-KT", "10-KT/A"}

// units are the units kept.
var units = []string{"USD", "USD/shares", "shares"}

// companyFacts is the shape of the SEC's company-facts answer. Each
// concept's body is decoded only when sherwood keeps the concept.
type companyFacts struct {
	Facts map[string]map[string]json.RawMessage `json:"facts"`
}

type conceptBody struct {
	Units map[string][]struct {
		Start string      `json:"start"`
		End   string      `json:"end"`
		Val   json.Number `json:"val"`
		Form  string      `json:"form"`
		Filed string      `json:"filed"`
	} `json:"units"`
}

// maxValueLen bounds a fact's number text.
const maxValueLen = 40

// ParseCompanyFacts reads a company-facts answer and returns the facts of
// the concepts sherwood reads (Concepts), from annual and quarterly
// reports, in a fixed order. A value repeated unchanged in later filings
// is kept once, under its first filing; a changed value (a restatement)
// is kept again under the filing that changed it.
func ParseCompanyFacts(body []byte) ([]Fact, error) {
	var cf companyFacts
	if err := json.Unmarshal(body, &cf); err != nil {
		return nil, fmt.Errorf("%w: company facts are not the expected JSON", ErrBadResponse)
	}
	if cf.Facts == nil {
		return nil, fmt.Errorf("%w: company facts hold no facts", ErrBadResponse)
	}
	var out []Fact
	for _, concept := range Concepts() {
		tax, name, _ := strings.Cut(concept, ":")
		raw, ok := cf.Facts[tax][name]
		if !ok {
			continue
		}
		var cb conceptBody
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&cb); err != nil {
			return nil, fmt.Errorf("%w: %s is not the expected JSON", ErrBadResponse, concept)
		}
		for _, unit := range units {
			for _, r := range cb.Units[unit] {
				if !slices.Contains(forms, r.Form) {
					continue
				}
				f := Fact{Concept: concept, Unit: unit, Form: r.Form}
				var err error
				if f.End, err = parseDay(r.End); err != nil {
					return nil, fmt.Errorf("%w: %s end %q", ErrBadResponse, concept, r.End)
				}
				if f.Filed, err = parseDay(r.Filed); err != nil {
					return nil, fmt.Errorf("%w: %s filed %q", ErrBadResponse, concept, r.Filed)
				}
				if r.Start != "" {
					if f.Start, err = parseDay(r.Start); err != nil || f.Start.After(f.End) {
						return nil, fmt.Errorf("%w: %s start %q", ErrBadResponse, concept, r.Start)
					}
				}
				text := r.Val.String()
				if len(text) > maxValueLen {
					return nil, fmt.Errorf("%w: %s value is too long", ErrBadResponse, concept)
				}
				if f.Value, err = decimal.NewFromString(text); err != nil {
					return nil, fmt.Errorf("%w: %s value is not a number", ErrBadResponse, concept)
				}
				out = append(out, f)
			}
		}
	}
	return dedupe(sumClasses(out)), nil
}

// classCounted is the cover-page concept a company with more than one class
// of common stock gives once per class, in the same filing.
const classCounted = "dei:EntityCommonStockSharesOutstanding"

// sumClasses adds up the per-class share counts a filing gives on its
// cover, so a company with several classes of stock counts all its shares.
// Each count in one filing, for one date, is taken as a class of its own.
func sumClasses(facts []Fact) []Fact {
	type key struct {
		end, filed time.Time
		form       string
	}
	at := map[key]int{}
	out := facts[:0]
	for _, f := range facts {
		if f.Concept != classCounted {
			out = append(out, f)
			continue
		}
		k := key{f.End, f.Filed, f.Form}
		if i, ok := at[k]; ok {
			out[i].Value = out[i].Value.Add(f.Value)
			continue
		}
		at[k] = len(out)
		out = append(out, f)
	}
	return out
}

func parseDay(s string) (time.Time, error) {
	return time.ParseInLocation(time.DateOnly, s, time.UTC)
}

// dedupe keeps each period's value once per change, under the first filing
// that gave it, and sorts the facts by concept, unit, period and filing.
func dedupe(facts []Fact) []Fact {
	slices.SortStableFunc(facts, compareFacts)
	out := facts[:0]
	for i, f := range facts {
		if i > 0 {
			p := out[len(out)-1]
			if p.Concept == f.Concept && p.Unit == f.Unit && p.Start.Equal(f.Start) && p.End.Equal(f.End) &&
				(p.Value.Equal(f.Value) || p.Filed.Equal(f.Filed)) {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func compareFacts(a, b Fact) int {
	return cmp.Or(
		cmp.Compare(a.Concept, b.Concept),
		cmp.Compare(a.Unit, b.Unit),
		a.Start.Compare(b.Start),
		a.End.Compare(b.End),
		a.Filed.Compare(b.Filed),
		cmp.Compare(a.Form, b.Form),
	)
}

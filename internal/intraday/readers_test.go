package intraday

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Prices during the day come from one source and nothing checks them, so only
// the pages may read them. This lists who names the table or this package;
// a new one here needs a decision, because a rule or an order that read them
// would trade on an unchecked price.
func TestOnlyThePagesReadPricesDuringTheDay(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := map[string]string{
		"internal/web/dayvalues.go":  "shows values and draws lines",
		"internal/web/stock.go":      "draws a stock's short ranges",
		"cmd/sherwood/dayprices.go":  "builds the sampler and never reads a price",
		"internal/intraday/":         "this package",
		"internal/store/migrations/": "creates the table",
	}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || !strings.HasSuffix(path, ".go") {
				return err
			}
			b, err := os.ReadFile(path) //nolint:gosec // the repo's own source files
			if err != nil {
				return err
			}
			if !strings.Contains(string(b), "intraday_prices") && !strings.Contains(string(b), "internal/intraday\"") {
				return nil
			}
			name := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
			for ok := range allowed {
				if name == ok || strings.HasSuffix(ok, "/") && strings.HasPrefix(name, ok) {
					return nil
				}
			}
			t.Errorf("%s reads prices during the day", name)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

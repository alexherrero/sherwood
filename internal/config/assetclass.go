package config

import (
	"slices"

	"github.com/alexherrero/sherwood/internal/coins"
)

// An AssetClass says what kind of security a symbol is. Rules, the risk
// check, the paper broker and the back-test treat every class the same way;
// the class labels a holding in the app and stands in for a missing sector.
type AssetClass string

// The asset classes a strategy file may name. A symbol the file gives no
// class is a stock.
const (
	ClassStock   AssetClass = "stock"
	ClassETF     AssetClass = "etf"
	ClassBondETF AssetClass = "bond_etf"
	// ClassCrypto is a coin, written CRYPTO:<code>. The symbol implies the
	// class: asset_classes never names one.
	ClassCrypto AssetClass = "crypto"
)

// assetClasses lists the classes asset_classes may name, in the order the
// refusal message gives them.
var assetClasses = []AssetClass{ClassStock, ClassETF, ClassBondETF}

// Label is the class's short tag in the app and the research export: empty
// for a stock, which carries no tag.
func (c AssetClass) Label() string {
	switch c {
	case ClassETF:
		return "ETF"
	case ClassBondETF:
		return "Bond ETF"
	case ClassCrypto:
		return "Crypto"
	default:
		return ""
	}
}

// ClassOf returns sym's asset class: crypto for a coin, the one the file
// gives it, or stock.
func (s *Strategy) ClassOf(sym string) AssetClass {
	if coins.IsSymbol(sym) {
		return ClassCrypto
	}
	if c, ok := s.AssetClasses[sym]; ok {
		return c
	}
	return ClassStock
}

// checkAssetClasses checks the asset_classes map: each key a symbol, each
// class one of assetClasses.
func checkAssetClasses(p *problems, classes map[string]string) map[string]AssetClass {
	symbols := make([]string, 0, len(classes))
	for sym := range classes {
		symbols = append(symbols, sym)
	}
	slices.Sort(symbols)
	out := make(map[string]AssetClass, len(classes))
	for _, sym := range symbols {
		if coins.IsSymbol(sym) {
			p.add("asset_classes has %s, a coin; a CRYPTO: symbol is always crypto, so leave it out", sym)
			continue
		}
		if len(sym) > maxSymbolLen || !symbolText.MatchString(sym) {
			p.add("asset_classes has %q, which is not a symbol (capital letters, digits, and one . or - for a share class)", sym)
			continue
		}
		c := AssetClass(classes[sym])
		if !slices.Contains(assetClasses, c) {
			p.add("asset_classes.%s is %q; give stock, etf or bond_etf", sym, classes[sym])
			continue
		}
		out[sym] = c
	}
	return out
}

// classSectors gives each ETF and bond ETF that has no sector its class name
// as its sector, so the sector limit counts it under its class.
func classSectors(sectors map[string]string, classes map[string]AssetClass) map[string]string {
	out := make(map[string]string, len(sectors)+len(classes))
	for sym, name := range sectors {
		out[sym] = name
	}
	for sym, c := range classes {
		if _, ok := out[sym]; !ok && c != ClassStock {
			out[sym] = string(c)
		}
	}
	return out
}

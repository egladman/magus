package buzzgen

import "go/types"

func mapkeysFamily() family {
	return family{name: "mapkeys", gaps: []Gap{gapMapKey}}
}

// mapWithKey is a map whose key lowered to key, which Buzz cannot hash.
func mapWithKey(t *types.Map, _ BuzzType, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapMapKey, "map key %s: a Buzz map key here is a scalar or an enum; whether an object may be one is not settled", t.Key())
}

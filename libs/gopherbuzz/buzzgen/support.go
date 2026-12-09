package buzzgen

// helper records that the module calls the support Buzz of the family
// named.
func (u *unit) helper(name string) { u.helpers[name] = true }

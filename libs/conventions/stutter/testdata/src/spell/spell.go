package spell

type Spell[T any] struct{}
type Registry struct{}

func NewSpell[T any]() (*Spell[T], error) { return nil, nil }   // want "spell.NewSpell repeats the package name"
func New() Registry                       { return Registry{} } // want "spell.New returns Registry"
func NewSpellFromFile() Spell[int]        { return Spell[int]{} }
func (Registry) NewSpell() *Spell[int]    { return nil }

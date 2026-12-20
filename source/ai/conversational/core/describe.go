package conversational

// ModelDescription identifies a model and the settings it runs with. It carries no credential and no
// transport detail, so a record embeds it as it is.
type ModelDescription struct {
	// Provider names the service behind the model, such as "anthropic".
	Provider string `json:"provider"`
	// ID is the provider's model id.
	ID string `json:"id"`
	// Settings is the model's options as key=value pairs sorted by key and joined by ";". The same options
	// give the same string, and an option the model has no value for is left out.
	Settings string `json:"settings"`
}

// Describer is implemented by a Model that can describe itself.
type Describer interface {
	Describe() ModelDescription
}

// Describe returns the description of m, and false when m does not implement Describer.
func Describe(m Model) (ModelDescription, bool) {
	d, ok := m.(Describer)
	if !ok {
		return ModelDescription{}, false
	}
	return d.Describe(), true
}

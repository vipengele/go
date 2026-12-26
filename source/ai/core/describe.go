package ai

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

// Describer is implemented by a model that can describe itself.
type Describer interface {
	Describe() ModelDescription
}

// Describe returns the description of v, and false when v does not implement Describer.
func Describe(v any) (ModelDescription, bool) {
	d, ok := v.(Describer)
	if !ok {
		return ModelDescription{}, false
	}
	return d.Describe(), true
}

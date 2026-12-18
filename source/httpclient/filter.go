package httpclient

// The order bands place the Filters this package and its callers provide. A Filter's order fixes
// where it sits in the chain: a lower order is outermost, so it sees the request first and the
// response last. A Filter with an order between two bands sits between them.
const (
	// OrderObservability places a Filter that records each request and response, outside
	// everything else, so it sees the request as the caller sent it.
	OrderObservability = 100

	// OrderExecutionContext places the Filter that sends the execution context in the request
	// headers, outside the retry Filter so that every attempt carries the same ID.
	OrderExecutionContext = 150

	// OrderAuth places a Filter that adds credentials to the request.
	OrderAuth = 200

	// OrderRetry places a Filter that sends a request again after a failed attempt.
	OrderRetry = 1000

	// OrderCircuitBreaker places a Filter that refuses requests while the target is failing.
	OrderCircuitBreaker = 1100

	// OrderRateLimiter places a Filter that limits how often requests are sent.
	OrderRateLimiter = 1200

	// OrderTimeout places a Filter that bounds the time of each attempt.
	OrderTimeout = 1300

	// OrderBulkhead places a Filter that limits how many requests are in flight at once.
	OrderBulkhead = 1400

	// OrderAttempt places a Filter that acts on each single attempt, just outside the Engine.
	OrderAttempt = 2000
)

// A Filter is a Transport that holds another and adds behaviour to each request and response. A
// chain places its Filters by Order, the lower outermost, and tells them apart by Name.
type Filter interface {
	// Name identifies the Filter within a chain. It is not empty, and a Filter added under the
	// name of another replaces it.
	Name() string

	// Order fixes where the Filter sits in the chain: a lower order is outermost.
	Order() int

	// Wrap returns the Transport that adds the Filter's behaviour and sends the request on
	// through next. It returns a non-nil Transport.
	Wrap(next Transport) Transport
}

// An OrderSharer is a Filter that states whether it accepts another Filter on its order. A chain
// refuses two Filters on one order unless each of them is an OrderSharer whose SharesOrder
// reports true; a Filter that is not an OrderSharer shares its order with none.
type OrderSharer interface {
	Filter

	// SharesOrder reports whether the Filter accepts another Filter on its order.
	SharesOrder() bool
}

// A FilterOption adjusts a Filter that NewFilter makes.
type FilterOption func(*funcFilter)

// AllowSharedOrder lets the Filter share its order with another Filter that allows it too. Filters
// on one order sit in the sequence they were added to the chain, the first outermost.
func AllowSharedOrder() FilterOption {
	return func(f *funcFilter) {
		f.shared = true
	}
}

// NewFilter returns a Filter called name, at order, whose Wrap calls wrap. The Filter is an
// OrderSharer, and shares its order only when AllowSharedOrder is among opts. A chain refuses
// the Filter when name is empty or wrap is nil.
func NewFilter(name string, order int, wrap func(next Transport) Transport, opts ...FilterOption) Filter {
	f := &funcFilter{name: name, order: order, wrap: wrap}

	for _, opt := range opts {
		opt(f)
	}

	return f
}

// funcFilter is the Filter NewFilter returns.
type funcFilter struct {
	name   string
	order  int
	wrap   func(next Transport) Transport
	shared bool
}

func (f *funcFilter) Name() string {
	return f.name
}

func (f *funcFilter) Order() int {
	return f.order
}

func (f *funcFilter) SharesOrder() bool {
	return f.shared
}

// Wrap returns nil when the Filter has no wrap function, which a chain refuses when it is built.
func (f *funcFilter) Wrap(next Transport) Transport {
	if f.wrap == nil {
		return nil
	}

	return f.wrap(next)
}

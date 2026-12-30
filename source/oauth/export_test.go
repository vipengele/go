package oauth

import "time"

// SetCallbackConnTimeout shortens how long c's callback server waits on a connection.
func SetCallbackConnTimeout(c *Client, d time.Duration) { c.callbackConnTimeout = d }

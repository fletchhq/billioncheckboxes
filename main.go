// Command billioncheckboxes runs the app: serve (the default), work, routes, and the
// commands in commands/. Run it with help for a list.
package main

import (
	"context"

	"github.com/fletchhq/billioncheckboxes/bootstrap"
)

func main() { bootstrap.App().Main(context.Background()) }

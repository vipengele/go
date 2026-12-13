module go.vipengele.org/cli/core

go 1.27.5

require (
	github.com/spf13/cobra v1.10.2
	github.com/spf13/pflag v1.1.0
	go.vipengele.org/cli/spec v0.3.0
	go.vipengele.org/cli/state v0.1.0
	go.vipengele.org/commons v0.2.0
	go.vipengele.org/config v0.2.0
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
)

replace go.vipengele.org/config => ../../config

replace go.vipengele.org/cli/spec => ../spec

replace go.vipengele.org/commons => ../../commons

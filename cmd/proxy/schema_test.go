package main

import (
	"flag"
	"os"
	"testing"

	"github.com/uwin/cnc-proxy/internal/proxyconfig"
)

// Register the real CLI flags in schema-only mode. No listeners or device
// connections are opened. The tray chooses its own platform-specific data dir.
func TestTraySchemaMatchesProxyFlags(t *testing.T) {
	oldArgs, oldFlags := os.Args, flag.CommandLine
	defer func() { os.Args, flag.CommandLine = oldArgs, oldFlags }()
	os.Args = []string{"cnc-proxy", "-print-config-schema"}
	flag.CommandLine = flag.NewFlagSet("cnc-proxy", flag.PanicOnError)
	main()
	options := make(map[string]proxyconfig.Option)
	for _, opt := range proxyconfig.Options() {
		if _, ok := options[opt.Name]; ok {
			t.Errorf("duplicate tray field %s", opt.Name)
		}
		if flag.Lookup(opt.Name) == nil {
			t.Errorf("unknown proxy flag %s", opt.Name)
		}
		options[opt.Name] = opt
	}
	flag.VisitAll(func(f *flag.Flag) {
		if f.Name == "print-config-schema" {
			return
		}
		opt, ok := options[f.Name]
		if !ok {
			t.Errorf("missing tray field %s", f.Name)
			return
		}
		if f.Name != "data-dir" && opt.Default != f.DefValue {
			t.Errorf("%s default is %q in tray and %q in proxy", f.Name, opt.Default, f.DefValue)
		}
	})
}

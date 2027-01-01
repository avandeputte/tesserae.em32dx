// Package em32dx carries the panel app's files, so that the setup program
// (./setup) can build and sign the package without a checkout of this
// repository or Tizen Studio.
package em32dx

import "embed"

// AppFS holds everything under app/ as it was when the program was built.
// Files whose names begin with "." or "_" are left out.
//
//go:embed app
var AppFS embed.FS

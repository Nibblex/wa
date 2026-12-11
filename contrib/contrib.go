// Package contrib holds the service files for wa sync. They are embedded in
// wa, so that `wa sync --install` writes these very files, filled with the
// real user and paths.
package contrib

import "embed"

// Files are the service files, by path under contrib/.
//
//go:embed systemd/wa-sync.service openrc/wa-sync runit/wa-sync/run runit/wa-sync/log/run s6/wa-sync/run s6/wa-sync/type dinit/wa-sync dinit/wa-sync.env
var Files embed.FS

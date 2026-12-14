package pathx

// WriteProbePrefix is the name prefix of the temp file the library handler
// creates to test whether a folder is writable (A142). The watcher drops
// events for names with this prefix so the probe's own create/write/remove
// does not show up as library noise; keep both sides on this constant.
const WriteProbePrefix = ".bookshop-write-check-"

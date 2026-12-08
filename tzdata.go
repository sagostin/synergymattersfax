package main

// Embed the timezone database as a fallback for hosts that don't have one
// (Windows PCs without Go installed, minimal Linux installs). Without it,
// time.LoadLocation("America/Vancouver") fails there and kills the service on
// the first received fax.
import _ "time/tzdata"

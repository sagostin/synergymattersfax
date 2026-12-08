package main

// Embed the timezone database as a fallback for hosts that don't have one
// (Windows PCs without Go installed, minimal Linux installs). Without it, named
// FAX_TIMEZONE values, including the default, fail to load there.
import _ "time/tzdata"

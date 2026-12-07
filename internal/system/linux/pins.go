package linux

// pins is the server's system.Pins: mounts below system.PinsDir, made from
// what was opened without following links.
type pins struct{ h *host }

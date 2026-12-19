// Package title identifies the games that use the Mognet backend. Each DS
// sends its title id at login (the second word of 0xD3).
package title

// Game is one game, in any region. Letters never cross games.
type Game string

// Games served.
const (
	FF3 Game = "ff3" // Final Fantasy III: Mognet
	RoF Game = "rof" // Final Fantasy Crystal Chronicles: Ring of Fates: MogMail
)

// Entry is a game in one region.
type Entry struct {
	Game   Game
	Region string // "us", "eu" or "jp"
}

// ids lists every title id seen in the ROMs. FF3 regions have separate
// GameSpy game names, so their players can't be friends; Ring of Fates
// shares one across regions.
var ids = map[uint32]Entry{
	1001: {FF3, "jp"}, // AFFJ
	1004: {FF3, "us"}, // AFFE
	1007: {FF3, "eu"}, // AFFP
	1006: {RoF, "jp"}, // AFXJ
	1015: {RoF, "us"}, // AFXE
	1016: {RoF, "eu"}, // AFXP
}

// Lookup returns the title for a login's title id.
func Lookup(id uint32) (Entry, bool) {
	e, ok := ids[id]
	return e, ok
}

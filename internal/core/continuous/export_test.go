package continuous

// FloorFigures and RoundStep open unexported helpers to the package's
// external tests, which share the core test fixtures and so cannot be part
// of the package.
var (
	FloorFigures = floorFigures
	RoundStep    = roundStep
)

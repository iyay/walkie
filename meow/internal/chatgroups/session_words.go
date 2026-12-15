package chatgroups

// SessionWords are the names a new session can get. They are short and easy to say, so a
// person can tell sessions apart on the phone. There are more words than the 99 session
// numbers, so a free word is always left for a new session.
var SessionWords = []string{
	// Stars.
	"lyra", "vega", "rigel", "deneb", "altair", "sirius", "castor", "pollux", "antares", "spica",
	"capella", "arcturus", "procyon", "mira", "mizar", "alcor", "electra", "maia", "merope", "taygeta",
	"celaeno", "pleione", "polaris", "saiph", "mintaka", "alnitak", "alnilam", "regulus", "denebola", "algol",
	"achernar", "canopus", "hadar", "shaula", "alphard", "alhena", "wezen", "adhara", "mirach", "almach",
	"hamal", "menkar", "schedar", "thuban", "kochab", "alioth", "dubhe", "merak", "phecda", "megrez",
	"alkaid", "mimosa", "acrux", "zosma", "sadr", "albireo", "tarazed", "enif", "markab", "algenib",
	// Star groups.
	"orion", "aquila", "cygnus", "draco", "hydra", "lupus", "lynx", "pavo", "tucana", "carina",
	"vela", "puppis", "norma", "musca", "indus", "grus", "mensa", "volans", "pictor", "fornax",
	"caelum", "lepus", "columba", "corvus", "crater", "libra", "gemini", "taurus", "aries", "pisces",
	"cetus", "perseus", "cepheus", "auriga", "bootes", "pegasus", "sagitta", "phoenix", "dorado", "pyxis",
	// Moons.
	"titan", "europa", "callisto", "triton", "oberon", "ariel", "miranda", "phobos", "deimos", "mimas",
	"janus", "pandora", "charon", "nereid",
	// Latin.
	"umbra", "vesper", "aurora", "nova", "stella", "luna", "terra", "ignis", "ventus", "nimbus",
	"lumen", "astra", "sidus", "flamma", "silva", "flora", "fauna", "aurum", "argentum", "vita",
	"anima", "fortuna", "gloria", "nebula", "cometa", "aether", "zephyr", "boreas", "auster", "oriens",
	"aequor", "unda", "petra", "arbor", "rosa", "viola", "laurus", "cedrus", "olea", "ursa",
	"falco", "tempus", "memoria", "carmen", "cantus", "domus", "porta", "turris", "orbis", "globus",
	"polus", "signum", "scutum", "ancora", "navis", "velum", "portus", "insula", "campus", "vallis",
	"fons", "rivus", "lacus", "imber", "pluvia", "fulmen", "caligo", "serenus", "clarus", "candidus",
	"aureus", "purpura", "favilla", "fulgur", "radius", "ardor",
	// Greek.
	"helios", "selene", "hesperus", "kosmos", "gaia", "ouranos", "hemera", "thalassa", "pontus", "okeanos",
	"kronos", "rhea", "theia", "phoebe", "themis", "tethys", "hyperion", "iapetus", "atlas", "metis",
	"nike", "iris", "hebe", "hestia", "athena", "apollo", "artemis", "hermes", "dione", "leto",
	"calypso", "circe", "ariadne", "daphne", "echo", "psyche", "tyche", "kairos", "chronos", "logos",
	"sophia", "alpha", "gamma", "delta", "omega", "sigma", "kappa", "theta", "lambda", "omicron",
	"delos", "naxos", "thera", "ithaca",
}

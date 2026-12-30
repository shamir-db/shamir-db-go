package receipt

// Function is the answer of DescribeFunction.
type Function struct {
	Name string `shamir:"name"`
	Lang string `shamir:"lang"`
	// LangVersion is that of the language of a function that has a source.
	LangVersion *uint32 `shamir:"lang_version"`
	Origin      string  `shamir:"origin,nullzero"`
	ABI         *uint32 `shamir:"abi"`
	Hash        string  `shamir:"hash,nullzero"`
	Size        *uint64 `shamir:"size"`
	Optimize    string  `shamir:"optimize"`
	// Tier is how the server runs it now, nil for a function that is not loaded.
	Tier  *FunctionTier `shamir:"tier"`
	State FunctionState `shamir:"state"`
}

// FunctionTier is how a function runs.
type FunctionTier struct {
	Tier          string `shamir:"tier"`
	Mode          string `shamir:"mode"`
	CallsObserved uint64 `shamir:"calls_observed"`
	UpgradeState  string `shamir:"upgrade_state"`
}

// FunctionState says whether a function can run. Kind is "loaded", "unloadable" with a
// Reason, or "corrupt" with the two hashes.
type FunctionState struct {
	Kind     string `shamir:"kind"`
	Reason   string `shamir:"reason"`
	Expected string `shamir:"expected"`
	Actual   string `shamir:"actual"`
}

// FunctionCode is the answer of ExportFunction. WASM is base64.
type FunctionCode struct {
	WASM   string `shamir:"wasm"`
	Source string `shamir:"source,nullzero"`
	Hash   string `shamir:"hash"`
}

// FunctionCheck is the answer of CheckFunction.
type FunctionCheck struct {
	OK        bool   `shamir:"ok"`
	Size      int64  `shamir:"size"`
	ABI       int64  `shamir:"abi"`
	Origin    string `shamir:"origin,nullzero"`
	Hash      string `shamir:"hash"`
	Functions int64  `shamir:"functions"`
	Imports   int64  `shamir:"imports"`
	Exports   int64  `shamir:"exports"`
}

// Functions is the answer of ListFunctions.
type Functions struct {
	Functions []FunctionEntry `shamir:"functions"`
}

// FunctionEntry is a function in a list.
type FunctionEntry struct {
	Name string `shamir:"name"`
	Kind string `shamir:"kind"`
}

// Validators is the answer of ListValidators for the whole server.
type Validators struct {
	Validators []ValidatorEntry `shamir:"validators"`
}

// ValidatorEntry is a validator in a list, with the tables that use it.
type ValidatorEntry struct {
	ID      string   `shamir:"id"`
	Name    string   `shamir:"name"`
	Kind    string   `shamir:"kind"`
	BoundIn []string `shamir:"bound_in"`
}

// FunctionFolders is the answer of ListFunctionFolders.
type FunctionFolders struct {
	Folders []string `shamir:"function_folders"`
}

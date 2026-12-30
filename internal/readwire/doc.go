// Package readwire validates strict numeric MessagePack trees for read-family
// values. It intentionally has no dependencies beyond the local MessagePack
// tree codec; repository-owned external values are checked through a caller
// supplied nested validator.
package readwire

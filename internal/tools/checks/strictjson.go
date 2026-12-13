package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// plainKey is the only spelling a key of a file the gate judges may take:
// lowercase ASCII letters, digits and hyphens. Go's JSON decoder matches a
// key to a field ignoring case (with Unicode folding), while the linter
// lowercases keys, so any other spelling could be read as one setting by the
// gate and another, or none, by the linter (DEC-STATIC-ANALYSIS-GATE).
var plainKey = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// CheckKeys walks the JSON document b and refuses what one reader could take
// differently from another: two keys of one object that are equal ignoring
// case (one decoder keeps the last, another merges them), any key not in
// plain form when plain is set, and anything after the first value. Errors
// name the key's path.
func CheckKeys(b []byte, plain bool) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := walkKeys(dec, "", plain); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("more than one JSON value")
	}
	return nil
}

// walkKeys reads one value from dec, checking the keys of every object in it.
func walkKeys(dec *json.Decoder, path string, plain bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]string{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			k := kt.(string)
			at := path + "." + k
			if prev, ok := seen[strings.ToLower(k)]; ok {
				return fmt.Errorf("key %q at %s repeats %q: a key may appear once", k, strings.TrimPrefix(at, "."), prev)
			}
			seen[strings.ToLower(k)] = k
			if plain && !plainKey.MatchString(k) {
				return fmt.Errorf("key %q at %s is not lowercase letters, digits and hyphens", k, strings.TrimPrefix(at, "."))
			}
			if err := walkKeys(dec, at, plain); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			if err := walkKeys(dec, fmt.Sprintf("%s[%d]", path, i), plain); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return nil
}

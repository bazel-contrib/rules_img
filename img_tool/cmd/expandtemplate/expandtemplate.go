package expandtemplate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/kvfile"
)

const (
	// buildTimestampKey is the volatile workspace status key Bazel writes for
	// every build: the build time in seconds since the Unix epoch.
	buildTimestampKey = "BUILD_TIMESTAMP"
	// buildTimestampRFC3339Key is the derived template variable holding
	// buildTimestampKey formatted as a UTC RFC 3339 timestamp.
	buildTimestampRFC3339Key = "BUILD_TIMESTAMP_RFC3339"
)

// stringOrStrings is a JSON type that unmarshals from either a single string or an array of strings.
type stringOrStrings []string

func (s *stringOrStrings) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = []string{single}
		return nil
	}
	var arr []string
	if err := json.Unmarshal(data, &arr); err != nil {
		return fmt.Errorf("expected string or []string, got: %s", string(data))
	}
	*s = arr
	return nil
}

// request represents the input JSON for template expansion
type request struct {
	BuildSettings              map[string]buildSetting    `json:"build_settings"`
	Templates                  map[string]json.RawMessage `json:"templates"`
	NewlineDelimitedListsFiles map[string]stringOrStrings `json:"newline_delimited_lists_files,omitempty"`
}

// buildSetting represents the "value" of the Bazel skylibs' BuildSettingInfo provider.
type buildSetting struct {
	value any
}

func (bs *buildSetting) UnmarshalJSON(data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("unmarshaling build setting: %w", err)
	}

	// upcast float to int if possible
	if f, ok := value.(float64); ok && f == float64(int(f)) {
		value = int(f)
	}
	bs.value = value

	switch v := value.(type) {
	case string, int, bool, []string:
		// Supported types
	default:
		return fmt.Errorf("unsupported build setting type: %v of type %T", value, v)
	}

	return nil
}

func (bs *buildSetting) MarshalJSON() ([]byte, error) {
	return json.Marshal(bs.value)
}

type buildSettings map[string]buildSetting

func (bs buildSettings) AsTemplateData() map[string]any {
	data := make(map[string]any, len(bs))
	for k, v := range bs {
		data[k] = v.value
	}
	return data
}

// ExpandTemplateProcess is the main entry point for the expand-template subcommand
func ExpandTemplateProcess(ctx context.Context, args []string) {
	// Define flags for stamp files and JSON variables
	var stampFiles []string
	var jsonVars []string
	var exposeKVs []string
	var jsonPathToRoots []string
	flagSet := flag.NewFlagSet("expand-template", flag.ExitOnError)
	flagSet.Func("stamp", "Path to a stamp file (can be specified multiple times)", func(s string) error {
		stampFiles = append(stampFiles, s)
		return nil
	})
	flagSet.Func("json-var", "Map JSON file into template data (format: path.to.key=file.json)", func(s string) error {
		jsonVars = append(jsonVars, s)
		return nil
	})
	flagSet.Func("expose-kv", "Expose keys from a KV array as template variables (format: path.to.kvarray)", func(s string) error {
		exposeKVs = append(exposeKVs, s)
		return nil
	})
	flagSet.Func("json-path-to-root", "Select a sub-path as root for a json-var (format: varname=path.to.root)", func(s string) error {
		jsonPathToRoots = append(jsonPathToRoots, s)
		return nil
	})

	// Parse flags
	if err := flagSet.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing flags: %v\n", err)
		os.Exit(1)
	}

	// Get positional arguments
	args = flagSet.Args()
	if len(args) != 2 {
		fmt.Fprintf(os.Stderr, "Usage: img expand-template [--stamp file]... [--json-var path=file.json]... [--json-path-to-root varname=path.to.root]... [--expose-kv path.to.kvarray]... <input.json> <output.json>\n")
		os.Exit(1)
	}

	inputPath := args[0]
	outputPath := args[1]

	if err := expandTemplates(inputPath, outputPath, stampFiles, jsonVars, jsonPathToRoots, exposeKVs); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func expandTemplates(inputPath, outputPath string, stampFiles []string, jsonVars []string, jsonPathToRoots []string, exposeKVs []string) error {
	// Read input JSON
	inputData, err := os.ReadFile(inputPath)
	if err != nil {
		return fmt.Errorf("reading input file: %w", err)
	}

	// Create template data map
	buildSettings := make(buildSettings)

	// Read stamp files and add their key-value pairs
	for _, stampFile := range stampFiles {
		if err := readStampFile(stampFile, buildSettings); err != nil {
			return fmt.Errorf("reading stamp file %s: %w", stampFile, err)
		}
	}

	var request request
	if err := json.Unmarshal(inputData, &request); err != nil {
		return fmt.Errorf("parsing input JSON: %w", err)
	}

	// Read newline-delimited list files and merge them into templates
	if err := mergeNewlineDelimitedFiles(&request); err != nil {
		return fmt.Errorf("merging newline-delimited files: %w", err)
	}

	// Add build settings to template data
	maps.Copy(buildSettings, request.BuildSettings)

	// Derive BUILD_TIMESTAMP_RFC3339 from the (volatile) BUILD_TIMESTAMP stamp value.
	deriveBuildTimestampRFC3339(buildSettings)

	templateData := buildSettings.AsTemplateData()

	// Process JSON variables into a separate map with case-insensitive keys
	jsonVarData := make(map[string]any)
	for _, jsonVar := range jsonVars {
		if err := processJSONVar(jsonVar, jsonVarData); err != nil {
			return fmt.Errorf("processing json-var %q: %w", jsonVar, err)
		}
	}

	// Apply json-path-to-root: select a sub-path as root for a json-var
	for _, ptr := range jsonPathToRoots {
		if err := applyPathToRoot(ptr, jsonVarData); err != nil {
			return fmt.Errorf("processing json-path-to-root %q: %w", ptr, err)
		}
	}

	// Normalize JSON var data to lowercase keys for case-insensitive access
	jsonVarData = makeCaseInsensitiveMap(jsonVarData)

	// Merge: start with jsonVarData, then overlay templateData (allowing overrides)
	finalData := make(map[string]any)
	maps.Copy(finalData, jsonVarData)
	maps.Copy(finalData, templateData)
	templateData = finalData
	// Expose keys from KV arrays as template variables
	prelude, err := variableDefinitionPrelude(templateData, exposeKVs)
	if err != nil {
		// if an error occurs here, it most likely indicates a missing path in the template data.
		// this should be handled gracefully.
		prelude = ""
	}
	output := make(map[string]json.RawMessage)

	// Expand each template
	for key, rawValue := range request.Templates {
		var valueStr string
		if err := json.Unmarshal(rawValue, &valueStr); err == nil {
			// Single string template
			templateStr := prelude + valueStr
			expanded, err := expandTemplate(templateStr, templateData)
			if err != nil {
				return fmt.Errorf("expanding template for key %q: %w", key, err)
			}
			output[key] = json.RawMessage(fmt.Sprintf("%q", expanded))
			continue
		}

		var valueList []string
		if err := json.Unmarshal(rawValue, &valueList); err == nil {
			// List of strings template
			expandedList := make([]string, len(valueList))
			for i, v := range valueList {
				templateStr := prelude + v
				expanded, err := expandTemplate(templateStr, templateData)
				if err != nil {
					return fmt.Errorf("expanding template for key %q index %d: %w", key, i, err)
				}
				expandedList[i] = expanded
			}

			if key == "tags" {
				// post-process tags to remove empty tags and duplicates
				slices.Sort(expandedList)
				expandedList = slices.Compact(expandedList)
			}

			marshaledList, err := json.Marshal(expandedList)
			if err != nil {
				return fmt.Errorf("marshaling expanded list for key %q: %w", key, err)
			}
			output[key] = json.RawMessage(marshaledList)
			continue
		}

		var valueMap map[string]string
		if err := json.Unmarshal(rawValue, &valueMap); err == nil {
			// Map of string to string template
			expandedMap := make(map[string]string)
			for k, v := range valueMap {
				templateStr := prelude + v
				expanded, err := expandTemplate(templateStr, templateData)
				if err != nil {
					return fmt.Errorf("expanding template for key %q map key %q: %w", key, k, err)
				}
				expandedMap[k] = expanded
			}

			marshaledMap, err := json.Marshal(expandedMap)
			if err != nil {
				return fmt.Errorf("marshaling expanded map for key %q: %w", key, err)
			}
			output[key] = json.RawMessage(marshaledMap)
			continue
		}

		return fmt.Errorf("template value for key %q is neither a string, list of strings, nor map of strings", key)
	}

	// Write output JSON
	outputData, err := json.MarshalIndent(output, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling output: %w", err)
	}
	if err := os.WriteFile(outputPath, outputData, 0o644); err != nil {
		return fmt.Errorf("writing output file: %w", err)
	}
	return nil
}

func expandTemplate(tmplStr string, data map[string]any) (string, error) {
	if tmplStr == "" {
		return "", nil
	}

	// Add custom template functions
	funcMap := template.FuncMap{
		"getkv":      getKVFromArray,
		"appendkv":   appendKV,
		"prependkv":  prependKV,
		"split":      strings.Split,
		"join":       strings.Join,
		"hasprefix":  strings.HasPrefix,
		"hassuffix":  strings.HasSuffix,
		"trimprefix": strings.TrimPrefix,
		"trimsuffix": strings.TrimSuffix,
		"rfc3339":    unixToRFC3339,
	}

	tmpl, err := template.New("expand").Funcs(funcMap).Parse(tmplStr)
	if err != nil {
		return "", fmt.Errorf("parsing template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("executing template: %w", err)
	}

	return buf.String(), nil
}

func defineVariable(varName, val string) string {
	// Adjacent declarations emit nothing. A right trim marker would also
	// consume leading whitespace from the user's template after the prelude.
	return fmt.Sprintf("{{ $%s := %q }}", varName, val)
}

func extractKeysFromKVArray(kvArray any) []string {
	var keys []string

	arr, ok := kvArray.([]any)
	if !ok {
		return keys
	}

	for _, item := range arr {
		if str, ok := item.(string); ok {
			parts := strings.SplitN(str, "=", 2)
			if len(parts) == 2 && isValidVariableName(parts[0]) {
				keys = append(keys, parts[0])
			}
		}
	}

	slices.Sort(keys)
	return keys
}

// isValidVariableName reports whether name can be used as a text/template
// variable name (after the leading "$").
// Keys like "bootstrap.memory_lock" are not valid variable names and would
// break the parsing of every template, so they are not exposed as variables.
// Their values are still reachable with the getkv function.
func isValidVariableName(name string) bool {
	if name == "" {
		return false
	}

	for _, r := range name {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}

	return true
}

func singleVariableDefinition(builder *strings.Builder, templateData map[string]any, exposeKV string) error {
	parts := strings.Split(exposeKV, ".")
	if len(parts) == 0 {
		return errors.New("empty expose-kv path")
	}
	// Navigate to the KV array
	current := templateData
	for i, part := range parts {
		if i == len(parts)-1 {
			// Last part: should be the KV array
			kvArray, ok := current[part]
			if !ok {
				return fmt.Errorf("path %q not found in template data", exposeKV)
			}

			// Extract keys from the KV array
			keys := extractKeysFromKVArray(kvArray)
			for _, key := range keys {
				builder.WriteString(defineVariable(key, getKVFromArray(kvArray, key)))
			}
		} else {
			// Intermediate part: navigate deeper
			next, ok := current[part].(map[string]any)
			if !ok {
				return fmt.Errorf("path %q not found in template data", exposeKV)
			}
			current = next
		}
	}
	return nil
}

func variableDefinitionPrelude(templateData map[string]any, exposeKVs []string) (string, error) {
	var prelude strings.Builder
	for _, exposeKV := range exposeKVs {
		if err := singleVariableDefinition(&prelude, templateData, exposeKV); err != nil {
			return "", fmt.Errorf("defining variables for %q: %w", exposeKV, err)
		}
	}
	return prelude.String(), nil
}

// getKVFromArray extracts an value from an OCI-style key-value pair array.
// The array contains strings in "KEY=VALUE" format.
// Returns the value if found, empty string otherwise.
func getKVFromArray(kvArray any, key string) string {
	// Handle []any (from JSON unmarshaling)
	if arr, ok := kvArray.([]any); ok {
		prefix := key + "="
		for _, item := range arr {
			if str, ok := item.(string); ok {
				if strings.HasPrefix(str, prefix) {
					return strings.TrimPrefix(str, prefix)
				}
			}
		}
	}

	// Handle []string
	if arr, ok := kvArray.([]string); ok {
		prefix := key + "="
		for _, str := range arr {
			if strings.HasPrefix(str, prefix) {
				return strings.TrimPrefix(str, prefix)
			}
		}
	}

	return ""
}

// appendKV finds a key-value pair in an array and appends a suffix to its value.
// Returns the modified value, or just the suffix if the key is not found.
// Example: appendkv .base.config.config.env "PATH" ":/custom/bin"
func appendKV(kvArray any, key string, suffix string) string {
	value := getKVFromArray(kvArray, key)
	return value + suffix
}

// prependKV finds a key-value pair in an array and prepends a prefix to its value.
// Returns the modified value, or just the prefix if the key is not found.
// Example: prependkv .base.config.config.env "PATH" "/custom/bin:"
func prependKV(kvArray any, key string, prefix string) string {
	value := getKVFromArray(kvArray, key)
	return prefix + value
}

// unixToRFC3339 converts a unix timestamp (seconds since the epoch) to a UTC
// RFC 3339 timestamp. The value may be a string or a number, as stamp values
// are strings while build settings may be integers. An empty value converts to
// the empty string, so that a template referencing an unset stamp variable
// stays empty instead of failing the build.
func unixToRFC3339(value any) (string, error) {
	var seconds int64
	switch v := value.(type) {
	case nil:
		return "", nil
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return "", nil
		}
		parsed, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return "", fmt.Errorf("parsing %q as a unix timestamp: %w", v, err)
		}
		seconds = parsed
	case int:
		seconds = int64(v)
	case int64:
		seconds = v
	case float64:
		seconds = int64(v)
	default:
		return "", fmt.Errorf("cannot convert %v of type %T to a unix timestamp", value, value)
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339), nil
}

// deriveBuildTimestampRFC3339 defines the BUILD_TIMESTAMP_RFC3339 template
// variable from Bazel's volatile BUILD_TIMESTAMP stamp value.
//
// The variable is always defined (as the empty string when no usable
// BUILD_TIMESTAMP is available, e.g. when stamping is inactive), so that
// templates referencing it render empty instead of "<no value>". An explicitly
// provided BUILD_TIMESTAMP_RFC3339 stamp value or build setting wins.
func deriveBuildTimestampRFC3339(settings buildSettings) {
	if _, ok := settings[buildTimestampRFC3339Key]; ok {
		return
	}
	// A malformed BUILD_TIMESTAMP is ignored rather than fatal: the derivation
	// runs for every template expansion, including ones that never reference the
	// timestamp. Use the rfc3339 template function for a hard error instead.
	formatted, err := unixToRFC3339(settings[buildTimestampKey].value)
	if err != nil {
		formatted = ""
	}
	settings[buildTimestampRFC3339Key] = buildSetting{value: formatted}
}

// readStampFile reads a Bazel stamp file and adds key-value pairs to the data map
func readStampFile(path string, data buildSettings) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening stamp file: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Split on first space to get key and value
		parts := strings.SplitN(line, " ", 2)
		if len(parts) == 2 {
			key := parts[0]
			value := parts[1]
			// always interpret as string
			data[key] = buildSetting{value: value}
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading stamp file: %w", err)
	}

	return nil
}

// mergeNewlineDelimitedFiles reads label/annotation/tag files and merges them
// into the matching template values. Each file may be JSON or newline-delimited
// text; see the kvfile package for the recognized formats.
func mergeNewlineDelimitedFiles(req *request) error {
	if len(req.NewlineDelimitedListsFiles) > 0 && req.Templates == nil {
		req.Templates = make(map[string]json.RawMessage)
	}
	for key, filePaths := range req.NewlineDelimitedListsFiles {
		// Parse every file for this key. Files holding KEY=VALUE pairs and
		// files holding a plain list cannot be mixed for the same key.
		sawKeyValue, sawList := false, false
		mergedPairs := make(map[string][]string)
		var mergedList []string
		for _, filePath := range filePaths {
			data, err := os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("reading file %s for key %q: %w", filePath, key, err)
			}
			parsed, err := kvfile.ParseFlexible(data)
			if err != nil {
				return fmt.Errorf("parsing file %s for key %q: %w", filePath, key, err)
			}
			switch parsed.Kind {
			case kvfile.KindKeyValue:
				sawKeyValue = true
				for k, values := range parsed.Pairs {
					mergedPairs[k] = append(mergedPairs[k], values...)
				}
			case kvfile.KindList:
				sawList = true
				mergedList = append(mergedList, parsed.List...)
			}
		}
		if sawKeyValue && sawList {
			return fmt.Errorf("files for key %q mix KEY=VALUE pairs and plain list entries", key)
		}
		if !sawKeyValue && !sawList {
			// Only empty files were provided: leave any existing value as-is.
			continue
		}

		existingRaw, exists := req.Templates[key]

		if sawKeyValue {
			// Handle as KEY=VALUE map. Values from files take precedence over
			// the existing template value for matching keys.
			finalMap := make(map[string]string)
			if exists {
				var existingMap map[string]string
				if err := json.Unmarshal(existingRaw, &existingMap); err != nil {
					return fmt.Errorf("template value for key %q is not a map, but file contains KEY=VALUE pairs", key)
				}
				maps.Copy(finalMap, existingMap)
			}
			maps.Copy(finalMap, kvfile.Flatten(mergedPairs))

			marshaled, err := json.Marshal(finalMap)
			if err != nil {
				return fmt.Errorf("marshaling merged map for key %q: %w", key, err)
			}
			req.Templates[key] = json.RawMessage(marshaled)
			continue
		}

		// Handle as list of strings, appending file entries to any existing value.
		var finalList []string
		if exists {
			var existingList []string
			if err := json.Unmarshal(existingRaw, &existingList); err == nil {
				finalList = append(finalList, existingList...)
				finalList = append(finalList, mergedList...)
			} else {
				var existingStr string
				if err := json.Unmarshal(existingRaw, &existingStr); err == nil {
					if existingStr != "" {
						finalList = append(finalList, existingStr)
					}
					finalList = append(finalList, mergedList...)
				} else {
					return fmt.Errorf("template value for key %q is neither a string nor list of strings", key)
				}
			}
		} else {
			finalList = mergedList
		}

		marshaled, err := json.Marshal(finalList)
		if err != nil {
			return fmt.Errorf("marshaling merged list for key %q: %w", key, err)
		}
		req.Templates[key] = json.RawMessage(marshaled)
	}

	return nil
}

// processJSONVar parses a --json-var flag value and injects JSON data into the template data.
// Format: path.to.key=file.json
// All JSON keys are converted to lowercase for case-insensitive template access.
func processJSONVar(jsonVar string, templateData map[string]any) error {
	// Split on first '=' to separate path from file
	parts := strings.SplitN(jsonVar, "=", 2)
	if len(parts) != 2 {
		return fmt.Errorf("invalid format, expected path=file.json")
	}

	path := parts[0]
	filePath := parts[1]

	// Read JSON file
	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("reading file %s: %w", filePath, err)
	}

	// Parse JSON into generic structure
	var jsonData any
	if err := json.Unmarshal(data, &jsonData); err != nil {
		return fmt.Errorf("parsing JSON from %s: %w", filePath, err)
	}

	// Split path into components (e.g., "parent.config" -> ["parent", "config"])
	pathParts := strings.Split(path, ".")
	if len(pathParts) == 0 {
		return fmt.Errorf("empty path")
	}

	// Navigate/create the nested structure and set the value
	current := templateData
	for i, part := range pathParts {
		if i == len(pathParts)-1 {
			// Last component: set the value with case-insensitive wrapping
			current[part] = makeCaseInsensitiveValue(jsonData)
		} else {
			// Intermediate component: create or navigate to nested map
			if existing, ok := current[part]; ok {
				if existingMap, ok := existing.(map[string]any); ok {
					current = existingMap
				} else {
					return fmt.Errorf("path component %q already exists but is not a map", part)
				}
			} else {
				newMap := make(map[string]any)
				current[part] = newMap
				current = newMap
			}
		}
	}

	return nil
}

// makeCaseInsensitiveMap recursively converts all map keys to lowercase for case-insensitive access
func makeCaseInsensitiveMap(data map[string]any) map[string]any {
	result := make(map[string]any, len(data))
	aliases := make(map[string]string)
	for k, v := range data {
		lower := strings.ToLower(k)
		if lower != k {
			// Prefer the exact lowercase key. Otherwise, the lexically
			// first spelling wins regardless of map iteration order.
			if _, exact := data[lower]; exact {
				continue
			}
			if prev, ok := aliases[lower]; ok && prev < k {
				continue
			}
			aliases[lower] = k
		}
		result[lower] = makeCaseInsensitiveValue(v)
	}

	return result
}

// makeCaseInsensitiveValue recursively converts values, lowercasing all map keys
func makeCaseInsensitiveValue(val any) any {
	switch v := val.(type) {
	case map[string]any:
		return makeCaseInsensitiveMap(v)
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			result[i] = makeCaseInsensitiveValue(item)
		}
		return result
	default:
		return v
	}
}

// applyPathToRoot takes a "varname=path.to.root" string, navigates into the
// json-var data at varname following the dot-separated path, and replaces the
// value at varname with the sub-object found at the path.
func applyPathToRoot(spec string, jsonVarData map[string]any) error {
	parts := strings.SplitN(spec, "=", 2)
	if len(parts) != 2 {
		return fmt.Errorf("invalid format, expected varname=path.to.root")
	}

	varName := parts[0]
	rootPath := parts[1]

	// Find the json-var: navigate to the varname using dot-separated path
	varParts := strings.Split(varName, ".")
	parentMap := jsonVarData
	for i, p := range varParts[:len(varParts)-1] {
		next, ok := parentMap[p]
		if !ok {
			return fmt.Errorf("json-var path component %q not found (full path: %s)", p, strings.Join(varParts[:i+1], "."))
		}
		nextMap, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("json-var path component %q is not a map", strings.Join(varParts[:i+1], "."))
		}
		parentMap = nextMap
	}

	leafKey := varParts[len(varParts)-1]
	value, ok := parentMap[leafKey]
	if !ok {
		return fmt.Errorf("json-var %q not found in template data", varName)
	}

	// Navigate into the value following rootPath
	pathParts := strings.Split(rootPath, ".")
	current := value
	for _, p := range pathParts {
		m, ok := current.(map[string]any)
		if !ok {
			return fmt.Errorf("cannot navigate into non-map at path component %q in root path %q", p, rootPath)
		}
		current, ok = m[p]
		if !ok {
			return fmt.Errorf("path component %q not found in root path %q", p, rootPath)
		}
	}

	// Replace the value at varName with the sub-object
	parentMap[leafKey] = current
	return nil
}

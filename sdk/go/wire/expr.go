package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// DataModelBytesMost is the maximum serialized UTF-8 byte length of View.model (32 KB).
	DataModelBytesMost = 32 << 10
	// DataModelKeysMost is the maximum total number of keys recursively across View.model.
	DataModelKeysMost = 128
	// DataModelDepthMost is the maximum nesting depth of View.model (root model is depth 1).
	DataModelDepthMost = 4
	// DataModelArrayMost is the maximum length of any array inside View.model.
	DataModelArrayMost = 256
	// DataModelStringMost is the maximum rune length of any leaf string in View.model or $expr.
	DataModelStringMost = 2000

	// ExprDepthMost is the maximum AST depth of a single $expr expression.
	ExprDepthMost = 8
	// ExprNodesMost is the maximum total AST nodes in a single $expr expression.
	ExprNodesMost = 200
	// ExprArgsMost is the maximum items in one [$expr] call array (op + args).
	ExprArgsMost = 16
	// SetActionKeysMost is the maximum keys mutated by a single Action.set target.
	SetActionKeysMost = 16

	// exprStringBytesMost caps the UTF-8 byte length returned by fmt and concat so nested expressions
	// cannot amplify memory exponentially beyond the bounded DataModel size.
	exprStringBytesMost = DataModelBytesMost
)

var forbiddenProtoKeys = []string{"__proto__", "constructor", "prototype"}

// isForbiddenProtoKey reports whether key or any dot-separated segment targets a JS prototype-chain property.
func isForbiddenProtoKey(key string) bool {
	if slices.Contains(forbiddenProtoKeys, key) {
		return true
	}
	if strings.Contains(key, ".") {
		for _, seg := range strings.Split(key, ".") {
			if slices.Contains(forbiddenProtoKeys, seg) {
				return true
			}
		}
	}
	return false
}

// isAllowlistedExprOp reports whether op is one of the exact 28 UI v14 allowlisted pure operators.
func isAllowlistedExprOp(op string) bool {
	return slices.Contains(ExprOps, op)
}

// CheckDataModel validates a UI v14 bounded DataModel against all size, key, depth, array, leaf-primitive,
// finite-number, and prototype-key rules.
func CheckDataModel(m *DataModel) error {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("model: %w", err)
	}
	return CheckDataModelJSON(raw)
}

// CheckDataModelJSON validates raw JSON bytes as a UI v14 bounded DataModel.
func CheckDataModelJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if len(trimmed) > DataModelBytesMost {
		return fmt.Errorf("model: serialized size %d exceeds %d bytes", len(trimmed), DataModelBytesMost)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("model: invalid JSON: %w", err)
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return errors.New("model: must be a JSON object")
	}
	totalKeys := 0
	return checkDataModelObject(root, 1, &totalKeys)
}

func checkDataModelObject(obj map[string]any, depth int, totalKeys *int) error {
	if depth > DataModelDepthMost {
		return fmt.Errorf("model: nesting depth exceeds %d", DataModelDepthMost)
	}
	for k, v := range obj {
		if k == "" || utf8.RuneCountInString(k) > 128 {
			return fmt.Errorf("model: key %q must be 1..128 characters", k)
		}
		if isForbiddenProtoKey(k) {
			return fmt.Errorf("model: forbidden prototype-chain key %q", k)
		}
		*totalKeys++
		if *totalKeys > DataModelKeysMost {
			return fmt.Errorf("model: total keys exceed %d", DataModelKeysMost)
		}
		if err := checkDataModelValue(v, depth, totalKeys); err != nil {
			return err
		}
	}
	return nil
}

func checkDataModelValue(v any, parentDepth int, totalKeys *int) error {
	switch x := v.(type) {
	case nil, bool:
		return nil
	case string:
		if utf8.RuneCountInString(x) > DataModelStringMost {
			return fmt.Errorf("model: leaf string exceeds %d characters", DataModelStringMost)
		}
		return nil
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("model: non-finite number %q", x.String())
		}
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return errors.New("model: non-finite number")
		}
		return nil
	case map[string]any:
		return checkDataModelObject(x, parentDepth+1, totalKeys)
	case []any:
		if parentDepth+1 > DataModelDepthMost {
			return fmt.Errorf("model: array nesting depth exceeds %d", DataModelDepthMost)
		}
		if len(x) > DataModelArrayMost {
			return fmt.Errorf("model: array length %d exceeds %d", len(x), DataModelArrayMost)
		}
		for _, elem := range x {
			if err := checkDataModelValue(elem, parentDepth+1, totalKeys); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("model: unsupported value type %T", v)
	}
}

// CheckExprCall validates a raw JSON {"$expr": [op, ...args]} binding object.
func CheckExprCall(raw json.RawMessage) error {
	arr, err := parseExprCall(raw)
	if err != nil {
		return err
	}
	nodes := 0
	return checkExprArray(arr, 1, &nodes, false)
}

func parseExprCall(raw json.RawMessage) ([]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("expr: empty expression")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("expr: invalid JSON: %w", err)
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, errors.New("expr: expected {$expr: [op, ...args]} object")
	}
	if len(obj) != 1 {
		return nil, errors.New("expr: object must contain only the $expr key")
	}
	arr, ok := obj["$expr"].([]any)
	if !ok {
		return nil, errors.New("expr: $expr must be an array")
	}
	return arr, nil
}

// CheckExprNode validates a raw JSON ExprNode (either {"$expr": [op, ...args]} or a finite JSON scalar).
func CheckExprNode(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("expr: empty node")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("expr: invalid JSON: %w", err)
	}
	nodes := 0
	return checkExprValue(doc, 0, &nodes, false, false)
}

func checkExprValue(v any, depth int, nodes *int, inMap bool, allowLookupObj bool) error {
	if depth > ExprDepthMost {
		return fmt.Errorf("expr: AST depth exceeds %d", ExprDepthMost)
	}
	*nodes++
	if *nodes > ExprNodesMost {
		return fmt.Errorf("expr: AST node count exceeds %d", ExprNodesMost)
	}
	switch x := v.(type) {
	case nil, bool:
		return nil
	case string:
		if utf8.RuneCountInString(x) > DataModelStringMost {
			return fmt.Errorf("expr: string literal exceeds %d characters", DataModelStringMost)
		}
		return nil
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("expr: non-finite number %q", x.String())
		}
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return errors.New("expr: non-finite number")
		}
		return nil
	case []any:
		return checkExprArray(x, depth+1, nodes, inMap)
	case map[string]any:
		if len(x) == 1 {
			if arr, ok := x["$expr"].([]any); ok {
				return checkExprArray(arr, depth+1, nodes, inMap)
			}
		}
		if allowLookupObj {
			if len(x) > DataModelKeysMost {
				return fmt.Errorf("expr: lookup table exceeds %d entries", DataModelKeysMost)
			}
			for k, val := range x {
				if isForbiddenProtoKey(k) {
					return fmt.Errorf("expr: forbidden prototype-chain key %q", k)
				}
				if err := checkExprValue(val, depth+1, nodes, inMap, false); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("expr: unexpected object in expression AST")
	default:
		return fmt.Errorf("expr: unsupported AST value %T", v)
	}
}

func checkExprArray(arr []any, depth int, nodes *int, inMap bool) error {
	if depth > ExprDepthMost {
		return fmt.Errorf("expr: AST depth exceeds %d", ExprDepthMost)
	}
	if len(arr) < 1 || len(arr) > ExprArgsMost {
		return fmt.Errorf("expr: call array length %d must be 1..%d", len(arr), ExprArgsMost)
	}
	*nodes++
	if *nodes > ExprNodesMost {
		return fmt.Errorf("expr: AST node count exceeds %d", ExprNodesMost)
	}
	op, ok := arr[0].(string)
	if !ok || !isAllowlistedExprOp(op) {
		return fmt.Errorf("expr: operator %v is not in the allowlist", arr[0])
	}
	if op == ExprOpMap {
		if inMap {
			return errors.New("expr: nested map is not allowed")
		}
		inMap = true
	}
	if op == ExprOpGet {
		if len(arr) < 2 {
			return errors.New("expr: get requires at least one path segment")
		}
		for _, seg := range arr[1:] {
			if s, ok := seg.(string); ok && isForbiddenProtoKey(s) {
				return fmt.Errorf("expr: forbidden prototype-chain key %q in get", s)
			}
		}
	}
	for i, arg := range arr[1:] {
		allowLookup := op == ExprOpLookup && i == 1
		if op == ExprOpLookup && i == 0 {
			if s, ok := arg.(string); ok && isForbiddenProtoKey(s) {
				return fmt.Errorf("expr: forbidden prototype-chain key %q in lookup", s)
			}
		}
		if err := checkExprValue(arg, depth, nodes, inMap, allowLookup); err != nil {
			return err
		}
	}
	return nil
}

// EvalExpr evaluates a validated UI v14 $expr node ({"$expr": [...]} or scalar) against model.
// Pure, deterministic, zero-side-effect, bounded by ExprDepthMost / ExprNodesMost; division by 0 returns nil safely.
func EvalExpr(raw json.RawMessage, model map[string]any) (any, error) {
	if err := CheckExprNode(raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	budget := ExprNodesMost * 4
	return evalAST(doc, model, nil, 0, &budget)
}

func evalAST(node any, model map[string]any, item any, depth int, budget *int) (any, error) {
	if depth > ExprDepthMost+2 {
		return nil, fmt.Errorf("expr: evaluation depth exceeds %d", ExprDepthMost)
	}
	*budget--
	if *budget < 0 {
		return nil, errors.New("expr: evaluation budget exceeded")
	}
	switch x := node.(type) {
	case nil, bool, string:
		return x, nil
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, nil
		}
		return f, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, nil
		}
		return x, nil
	case map[string]any:
		if arr, ok := x["$expr"].([]any); ok && len(x) == 1 {
			return evalCall(arr, model, item, depth+1, budget)
		}
		return x, nil
	case []any:
		return evalCall(x, model, item, depth+1, budget)
	default:
		return nil, nil
	}
}

func evalCall(arr []any, model map[string]any, item any, depth int, budget *int) (any, error) {
	if len(arr) == 0 {
		return nil, errors.New("expr: empty call")
	}
	op, _ := arr[0].(string)
	args := arr[1:]

	evalArg := func(i int) (any, error) {
		if i >= len(args) {
			return nil, nil
		}
		return evalAST(args[i], model, item, depth, budget)
	}

	switch op {
	case ExprOpIf:
		if len(args) < 2 {
			return nil, nil
		}
		cond, err := evalArg(0)
		if err != nil {
			return nil, err
		}
		if truthy(cond) {
			return evalArg(1)
		}
		if len(args) >= 3 {
			return evalArg(2)
		}
		return nil, nil
	case ExprOpAnd:
		for i := range args {
			v, err := evalArg(i)
			if err != nil {
				return nil, err
			}
			if !truthy(v) {
				return false, nil
			}
		}
		return true, nil
	case ExprOpOr:
		for i := range args {
			v, err := evalArg(i)
			if err != nil {
				return nil, err
			}
			if truthy(v) {
				return true, nil
			}
		}
		return false, nil
	case ExprOpNot:
		v, err := evalArg(0)
		if err != nil {
			return nil, err
		}
		return !truthy(v), nil
	case ExprOpMap:
		if len(args) < 2 {
			return []any{}, nil
		}
		listVal, err := evalArg(0)
		if err != nil {
			return nil, err
		}
		list, ok := listVal.([]any)
		if !ok {
			return []any{}, nil
		}
		if len(list) > DataModelArrayMost {
			return nil, fmt.Errorf("expr: map input length exceeds %d", DataModelArrayMost)
		}
		out := make([]any, 0, len(list))
		for _, elem := range list {
			res, err := evalAST(args[1], model, elem, depth, budget)
			if err != nil {
				return nil, err
			}
			out = append(out, res)
		}
		return out, nil
	}

	vals := make([]any, len(args))
	for i := range args {
		v, err := evalArg(i)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}

	switch op {
	case ExprOpAdd:
		sum := 0.0
		for _, v := range vals {
			n, ok := toNumber(v)
			if !ok {
				return nil, nil
			}
			sum += n
		}
		return finiteOrNil(sum), nil
	case ExprOpSub:
		if len(vals) == 0 {
			return nil, nil
		}
		a, ok := toNumber(vals[0])
		if !ok {
			return nil, nil
		}
		if len(vals) == 1 {
			return finiteOrNil(-a), nil
		}
		for _, v := range vals[1:] {
			b, ok := toNumber(v)
			if !ok {
				return nil, nil
			}
			a -= b
		}
		return finiteOrNil(a), nil
	case ExprOpMul:
		prod := 1.0
		for _, v := range vals {
			n, ok := toNumber(v)
			if !ok {
				return nil, nil
			}
			prod *= n
		}
		return finiteOrNil(prod), nil
	case ExprOpDiv:
		if len(vals) < 2 {
			return nil, nil
		}
		a, okA := toNumber(vals[0])
		b, okB := toNumber(vals[1])
		if !okA || !okB || b == 0 {
			return nil, nil
		}
		return finiteOrNil(a / b), nil
	case ExprOpMod:
		if len(vals) < 2 {
			return nil, nil
		}
		a, okA := toNumber(vals[0])
		b, okB := toNumber(vals[1])
		if !okA || !okB || b == 0 {
			return nil, nil
		}
		return finiteOrNil(math.Mod(a, b)), nil
	case ExprOpRound:
		if len(vals) < 1 {
			return nil, nil
		}
		a, ok := toNumber(vals[0])
		if !ok {
			return nil, nil
		}
		digits := 0
		if len(vals) >= 2 {
			if d, ok := toNumber(vals[1]); ok {
				digits = int(math.Max(0, math.Min(10, math.Trunc(d))))
			}
		}
		pow := math.Pow(10, float64(digits))
		return finiteOrNil(math.Round(a*pow) / pow), nil
	case ExprOpClamp:
		if len(vals) < 3 {
			return nil, nil
		}
		v, okV := toNumber(vals[0])
		lo, okLo := toNumber(vals[1])
		hi, okHi := toNumber(vals[2])
		if !okV || !okLo || !okHi {
			return nil, nil
		}
		return finiteOrNil(math.Max(lo, math.Min(hi, v))), nil
	case ExprOpMin:
		if len(vals) == 0 {
			return nil, nil
		}
		best, ok := toNumber(vals[0])
		if !ok {
			return nil, nil
		}
		for _, v := range vals[1:] {
			n, ok := toNumber(v)
			if !ok {
				return nil, nil
			}
			if n < best {
				best = n
			}
		}
		return finiteOrNil(best), nil
	case ExprOpMax:
		if len(vals) == 0 {
			return nil, nil
		}
		best, ok := toNumber(vals[0])
		if !ok {
			return nil, nil
		}
		for _, v := range vals[1:] {
			n, ok := toNumber(v)
			if !ok {
				return nil, nil
			}
			if n > best {
				best = n
			}
		}
		return finiteOrNil(best), nil
	case ExprOpEq:
		if len(vals) < 2 {
			return false, nil
		}
		return exprEqual(vals[0], vals[1]), nil
	case ExprOpNe:
		if len(vals) < 2 {
			return false, nil
		}
		return !exprEqual(vals[0], vals[1]), nil
	case ExprOpLt, ExprOpLte, ExprOpGt, ExprOpGte:
		if len(vals) < 2 {
			return false, nil
		}
		a, okA := toNumber(vals[0])
		b, okB := toNumber(vals[1])
		if !okA || !okB {
			return false, nil
		}
		switch op {
		case ExprOpLt:
			return a < b, nil
		case ExprOpLte:
			return a <= b, nil
		case ExprOpGt:
			return a > b, nil
		default:
			return a >= b, nil
		}
	case ExprOpFmt:
		if len(vals) == 0 {
			return "", nil
		}
		return evalFmt(exprString(vals[0]), vals[1:], exprStringBytesMost)
	case ExprOpConcat:
		var b strings.Builder
		for _, v := range vals {
			s := exprString(v)
			if len(s) > exprStringBytesMost-b.Len() {
				return nil, fmt.Errorf("expr: concatenated string exceeds %d bytes", exprStringBytesMost)
			}
			b.WriteString(s)
		}
		return b.String(), nil
	case ExprOpFixed:
		if len(vals) < 1 {
			return "", nil
		}
		n, ok := toNumber(vals[0])
		if !ok {
			return "", nil
		}
		digits := 0
		if len(vals) >= 2 {
			if d, ok := toNumber(vals[1]); ok {
				digits = int(math.Max(0, math.Min(10, math.Trunc(d))))
			}
		}
		return strconv.FormatFloat(n, 'f', digits, 64), nil
	case ExprOpPercent:
		if len(vals) < 1 {
			return "", nil
		}
		n, ok := toNumber(vals[0])
		if !ok {
			return "", nil
		}
		digits := 0
		if len(vals) >= 2 {
			if d, ok := toNumber(vals[1]); ok {
				digits = int(math.Max(0, math.Min(10, math.Trunc(d))))
			}
		}
		scaled := n * 100
		if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
			return "", nil
		}
		return strconv.FormatFloat(scaled, 'f', digits, 64) + "%", nil
	case ExprOpGet:
		var cur any = model
		if len(vals) == 1 && vals[0] == "$item" {
			return normalizeExprNumber(item), nil
		}
		start := 0
		if len(vals) > 0 {
			if s, ok := vals[0].(string); ok && s == "$item" {
				cur = item
				start = 1
			}
		}
		for _, seg := range vals[start:] {
			switch s := seg.(type) {
			case string:
				if isForbiddenProtoKey(s) {
					return nil, nil
				}
				for _, part := range strings.Split(s, ".") {
					if isForbiddenProtoKey(part) {
						return nil, nil
					}
					m, ok := cur.(map[string]any)
					if !ok {
						return nil, nil
					}
					cur = m[part]
				}
			default:
				idxNum, ok := toNumber(seg)
				if !ok {
					return nil, nil
				}
				arrVal, ok := cur.([]any)
				if !ok {
					return nil, nil
				}
				t := math.Trunc(idxNum)
				if t < 0 || t >= float64(len(arrVal)) {
					return nil, nil
				}
				cur = arrVal[int(t)]
			}
		}
		return normalizeExprNumber(cur), nil
	case ExprOpLen:
		if len(vals) < 1 {
			return float64(0), nil
		}
		switch x := vals[0].(type) {
		case string:
			return float64(utf8.RuneCountInString(x)), nil
		case []any:
			return float64(len(x)), nil
		case map[string]any:
			return float64(len(x)), nil
		default:
			return float64(0), nil
		}
	case ExprOpIndex:
		if len(vals) < 2 {
			return nil, nil
		}
		idxNum, ok := toNumber(vals[1])
		if !ok {
			return nil, nil
		}
		t := math.Trunc(idxNum)
		if list, ok := vals[0].([]any); ok && t >= 0 && t < float64(len(list)) {
			return normalizeExprNumber(list[int(t)]), nil
		}
		return nil, nil
	case ExprOpLookup:
		if len(vals) < 2 {
			return nil, nil
		}
		key := exprString(vals[0])
		if isForbiddenProtoKey(key) {
			return nil, nil
		}
		if tbl, ok := vals[1].(map[string]any); ok {
			if v, exists := tbl[key]; exists {
				return normalizeExprNumber(v), nil
			}
			if len(vals) >= 3 {
				return vals[2], nil
			}
			return nil, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("expr: unknown op %q", op)
	}
}

func normalizeExprNumber(v any) any {
	if num, ok := v.(json.Number); ok {
		f, ok := toNumber(num)
		if !ok {
			return nil
		}
		return f
	}
	return v
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64, int, int64, json.Number:
		n, ok := toNumber(x)
		return ok && n != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return false
	}
}

func toNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func finiteOrNil(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

func exprEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	na, okA := toNumber(a)
	nb, okB := toNumber(b)
	if okA || okB {
		return okA && okB && na == nb
	}
	switch va := a.(type) {
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !exprEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, av := range va {
			bv, exists := vb[k]
			if !exists || !exprEqual(av, bv) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a, b)
	}
}

func exprString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

// evalFmt performs single-pass left-to-right "{0}".."{N-1}" substitution while refusing to allocate
// past maxBytes.
func evalFmt(tpl string, vals []any, maxBytes int) (string, error) {
	if len(vals) == 0 {
		if len(tpl) > maxBytes {
			return "", fmt.Errorf("expr: formatted string exceeds %d bytes", maxBytes)
		}
		return tpl, nil
	}
	args := make([]string, len(vals))
	for i, v := range vals {
		args[i] = exprString(v)
	}
	var b strings.Builder
	for i := 0; i < len(tpl); {
		if tpl[i] == '{' {
			if idx, end, ok := matchFmtPlaceholder(tpl, i, len(args)); ok {
				s := args[idx]
				if len(s) > maxBytes-b.Len() {
					return "", fmt.Errorf("expr: formatted string exceeds %d bytes", maxBytes)
				}
				b.WriteString(s)
				i = end
				continue
			}
		}
		if b.Len() >= maxBytes {
			return "", fmt.Errorf("expr: formatted string exceeds %d bytes", maxBytes)
		}
		b.WriteByte(tpl[i])
		i++
	}
	return b.String(), nil
}

func matchFmtPlaceholder(tpl string, start, argCount int) (idx, end int, ok bool) {
	j := start + 1
	if j >= len(tpl) || tpl[j] < '0' || tpl[j] > '9' {
		return 0, 0, false
	}
	if tpl[j] == '0' && j+1 < len(tpl) && tpl[j+1] >= '0' && tpl[j+1] <= '9' {
		return 0, 0, false
	}
	n := 0
	for j < len(tpl) && tpl[j] >= '0' && tpl[j] <= '9' {
		n = n*10 + int(tpl[j]-'0')
		if n >= argCount {
			return 0, 0, false
		}
		j++
	}
	if j >= len(tpl) || tpl[j] != '}' {
		return 0, 0, false
	}
	return n, j + 1, true
}

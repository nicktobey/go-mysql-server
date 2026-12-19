// Copyright 2024 Dolthub, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package jsontests

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/expression"
	"github.com/dolthub/go-mysql-server/sql/expression/function/json"
	"github.com/dolthub/go-mysql-server/sql/types"
)

var sqlCtx = sql.NewEmptyContext()

type prepareJsonValue = func(*testing.T, interface{}) interface{}

type jsonFormatTest struct {
	name        string
	prepareFunc prepareJsonValue
}

var jsonFormatTests = []jsonFormatTest{
	{
		name: "string",
		prepareFunc: func(t *testing.T, js interface{}) interface{} {
			jsonString, _, err := types.Text.Convert(sqlCtx, js)
			require.NoError(t, err)
			return jsonString
		},
	},
	{
		name: "JsonDocument",
		prepareFunc: func(t *testing.T, js interface{}) interface{} {
			doc, _, err := types.JSON.Convert(sqlCtx, js)
			require.NoError(t, err)
			val, err := doc.(sql.JSONWrapper).ToInterface(t.Context())
			require.NoError(t, err)
			return types.JSONDocument{Val: val}
		},
	},
	{
		name: "LazyJsonDocument",
		prepareFunc: func(t *testing.T, js interface{}) interface{} {
			doc, _, err := types.JSON.Convert(sqlCtx, js)
			require.NoError(t, err)
			bytes, err := types.MarshallJson(sqlCtx, doc.(sql.JSONWrapper))
			require.NoError(t, err)
			return types.NewLazyJSONDocument(bytes)
		},
	},
}

type testCase struct {
	f        sql.Expression
	row      sql.Row
	expected interface{}
	err      error
	name     string
}

func buildGetFieldExpressions(t *testing.T, construct func(*sql.Context, ...sql.Expression) (sql.Expression, error), argCount int) sql.Expression {
	expressions := make([]sql.Expression, 0, argCount)
	for i := 0; i < argCount; i++ {
		expressions = append(expressions, expression.NewGetField(i, types.LongText, "arg"+strconv.Itoa(i), false))
	}

	result, err := construct(sql.NewEmptyContext(), expressions...)
	require.NoError(t, err)

	return result
}

func RunJsonTests(t *testing.T, testCases []testCase) {
	for _, tstC := range testCases {
		var paths []string
		for _, path := range tstC.row[1:] {
			if _, ok := path.(string); ok {
				paths = append(paths, path.(string))
			}
		}

		t.Run(tstC.name+"."+tstC.f.String()+"."+strings.Join(paths, ","), func(t *testing.T) {
			req := require.New(t)
			result, err := tstC.f.Eval(sqlCtx, tstC.row)
			if tstC.err == nil {
				req.NoError(err)

				var expect interface{}
				if tstC.expected != nil {
					expect, _, err = types.JSON.Convert(sqlCtx, tstC.expected)
					if err != nil {
						panic("Bad test string. Can't convert string to JSONDocument: " + tstC.expected.(string))
					}
				}

				cmp, err := types.JSON.Compare(sqlCtx, expect, result)
				req.NoError(err)
				if cmp != 0 {
					t.Error("Not equal:")
					t.Errorf("expected: %v", expect)
					t.Errorf("actual: %v", result)
					t.Fail()
				}
			} else {
				req.Error(err, "Expected an error but got %v", result)
				req.Contains(err.Error(), tstC.err.Error())
			}
		})
	}
}

func RunJsonEscapedPathTests(t *testing.T, prepare prepareJsonValue) {
	extractFn := buildGetFieldExpressions(t, json.NewJSONExtract, 2)
	insertFn := buildGetFieldExpressions(t, json.NewJSONInsert, 3)
	replaceFn := buildGetFieldExpressions(t, json.NewJSONReplace, 3)
	setFn := buildGetFieldExpressions(t, json.NewJSONSet, 3)
	removeFn := buildGetFieldExpressions(t, json.NewJSONRemove, 2)

	marshalObject := func(t *testing.T, key string, val float64) string {
		t.Helper()
		b, err := types.MarshallJsonValue(map[string]interface{}{key: val})
		require.NoError(t, err)
		return string(b)
	}

	assertDocEquals := func(t *testing.T, expected interface{}, actual interface{}) {
		t.Helper()
		wrapper, ok := actual.(sql.JSONWrapper)
		require.True(t, ok, "expected sql.JSONWrapper, got %T", actual)
		// Ensure the document's raw JSON bytes are valid and unmarshal cleanly.
		_, err := wrapper.ToInterface(sqlCtx)
		require.NoError(t, err)
		expDoc, _, err := types.JSON.Convert(sqlCtx, expected)
		require.NoError(t, err)
		cmp, err := types.JSON.Compare(sqlCtx, expDoc, wrapper)
		require.NoError(t, err)
		require.Equalf(t, 0, cmp, "expected %v, got %v", expDoc, wrapper)
	}

	t.Run("insert unicode newline escape then lookup via alternate escapes", func(t *testing.T) {
		doc := prepare(t, `{}`)
		updated, err := insertFn.Eval(sqlCtx, sql.Row{doc, `$."b\u000A"`, 1})
		require.NoError(t, err)
		assertDocEquals(t, types.JSONDocument{Val: map[string]interface{}{"b\n": float64(1)}}, updated)

		for _, path := range []string{`$."b\n"`, `$."b\u000A"`, `$."b\u000a"`} {
			got, err := extractFn.Eval(sqlCtx, sql.Row{updated, path})
			require.NoError(t, err, "path %s", path)
			require.NotNil(t, got, "path %s", path)
			assertDocEquals(t, `1`, got)
		}
	})

	t.Run("multiple escape representations match existing keys without duplicates", func(t *testing.T) {
		cases := []struct {
			name  string
			key   string
			paths []string
		}{
			{
				name:  "newline escapes",
				key:   "b\n",
				paths: []string{`$."b\n"`, `$."b\u000A"`, `$."b\u000a"`},
			},
			{
				name:  "tab escapes",
				key:   "b\t",
				paths: []string{`$."b\t"`, `$."b\u0009"`},
			},
			{
				name:  "carriage return escapes",
				key:   "b\r",
				paths: []string{`$."b\r"`, `$."b\u000D"`, `$."b\u000d"`},
			},
			{
				name:  "control hex case insensitivity",
				key:   "a\x0bb",
				paths: []string{`$."a\u000bb"`, `$."a\u000Bb"`},
			},
			{
				name:  "escaped forward slash",
				key:   "a/b",
				paths: []string{`$."a/b"`, `$."a\/b"`, `$."a\u002fb"`, `$."a\u002Fb"`},
			},
			{
				name:  "printable unicode escape",
				key:   "a",
				paths: []string{`$.a`, `$."a"`, `$."\u0061"`},
			},
			{
				name:  "quote escapes",
				key:   `"`,
				paths: []string{`$."\""`, `$."\u0022"`},
			},
			{
				name:  "backslash escapes",
				key:   `\`,
				paths: []string{`$."\\"`, `$."\u005C"`, `$."\u005c"`},
			},
			{
				name:  "surrogate pair",
				key:   "😀",
				paths: []string{`$."😀"`, `$."\uD83D\uDE00"`, `$."\ud83d\ude00"`},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				initialJSON := marshalObject(t, tc.key, 1)
				initialExpected := types.JSONDocument{Val: map[string]interface{}{tc.key: float64(1)}}
				replacedExpected := types.JSONDocument{Val: map[string]interface{}{tc.key: float64(2)}}

				for _, path := range tc.paths {
					doc := prepare(t, initialJSON)

					// Lookup must find the existing key.
					got, err := extractFn.Eval(sqlCtx, sql.Row{doc, path})
					require.NoError(t, err, "lookup %s", path)
					require.NotNil(t, got, "lookup %s returned nil", path)
					assertDocEquals(t, `1`, got)

					// Insert on existing key must be a no-op (must not create duplicate keys).
					inserted, err := insertFn.Eval(sqlCtx, sql.Row{prepare(t, initialJSON), path, 2})
					require.NoError(t, err, "insert %s", path)
					assertDocEquals(t, initialExpected, inserted)

					// Replace must update the existing key.
					replaced, err := replaceFn.Eval(sqlCtx, sql.Row{prepare(t, initialJSON), path, 2})
					require.NoError(t, err, "replace %s", path)
					assertDocEquals(t, replacedExpected, replaced)

					// Set must update the existing key without duplicating.
					setDoc, err := setFn.Eval(sqlCtx, sql.Row{prepare(t, initialJSON), path, 2})
					require.NoError(t, err, "set %s", path)
					assertDocEquals(t, replacedExpected, setDoc)
					if jb, ok := setDoc.(types.JSONBytes); ok {
						rawBytes, err := jb.GetBytes(sqlCtx)
						require.NoError(t, err)
						require.Equal(t, 1, strings.Count(string(rawBytes), ":"), "duplicate key in bytes: %s", string(rawBytes))
					}

					// Remove must delete the key.
					removed, err := removeFn.Eval(sqlCtx, sql.Row{prepare(t, initialJSON), path})
					require.NoError(t, err, "remove %s", path)
					assertDocEquals(t, `{}`, removed)
				}
			})
		}
	})

	t.Run("insert keys with quotes and backslashes produces valid JSON", func(t *testing.T) {
		cases := []struct {
			name string
			path string
			key  string
		}{
			{"escaped quote", `$."a\"b"`, `a"b`},
			{"unicode quote", `$."a\u0022b"`, `a"b`},
			{"escaped backslash", `$."a\\b"`, `a\b`},
			{"unicode backslash", `$."a\u005Cb"`, `a\b`},
			{"escaped backslash and quote", `$."a\\\"b"`, `a\"b`},
			{"trailing backslash", `$."a\\"`, `a\`},
			{"all short escapes", `$."a\b\f\n\r\t\/\\\""`, "a\b\f\n\r\t/\\\""},
			{"surrogate pair", `$."\uD83D\uDE00"`, "😀"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				doc := prepare(t, `{}`)
				updated, err := insertFn.Eval(sqlCtx, sql.Row{doc, tc.path, 1})
				require.NoError(t, err)
				assertDocEquals(t, types.JSONDocument{Val: map[string]interface{}{tc.key: float64(1)}}, updated)

				got, err := extractFn.Eval(sqlCtx, sql.Row{updated, tc.path})
				require.NoError(t, err)
				require.NotNil(t, got)
				assertDocEquals(t, `1`, got)
			})
		}
	})

	t.Run("invalid escape sequences return error", func(t *testing.T) {
		invalidPaths := []string{
			`$."a\q"`,
			`$."a\u12"`,
			`$."a\uZZZZ"`,
			`$."a\uD800"`,
			"$." + "\"a\nb\"",
		}
		for _, path := range invalidPaths {
			doc := prepare(t, `{"a": 1}`)
			_, err := extractFn.Eval(sqlCtx, sql.Row{doc, path})
			require.Error(t, err, "lookup %q should fail", path)
			_, err = insertFn.Eval(sqlCtx, sql.Row{prepare(t, `{"a": 1}`), path, 1})
			require.Error(t, err, "insert %q should fail", path)
			_, err = replaceFn.Eval(sqlCtx, sql.Row{prepare(t, `{"a": 1}`), path, 1})
			require.Error(t, err, "replace %q should fail", path)
			_, err = setFn.Eval(sqlCtx, sql.Row{prepare(t, `{"a": 1}`), path, 1})
			require.Error(t, err, "set %q should fail", path)
			_, err = removeFn.Eval(sqlCtx, sql.Row{prepare(t, `{"a": 1}`), path})
			require.Error(t, err, "remove %q should fail", path)
		}
	})
}

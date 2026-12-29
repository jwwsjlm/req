package util

import (
	"encoding/base64"
	"reflect"
	"strings"
)

// IsJSONType method is to check JSON content type or not
func IsJSONType(ct string) bool {
	return strings.Contains(ct, "json")
}

// IsXMLType method is to check XML content type or not
func IsXMLType(ct string) bool {
	return strings.Contains(ct, "xml")
}

// GetPointer return the pointer of the interface.
func GetPointer(v any) any {
	p := reflect.ValueOf(v)
	if p.Kind() != reflect.Pointer {
		return reflect.New(p.Type()).Interface()
	}
	if p.IsNil() {
		p = reflect.New(p.Type().Elem())
	}
	if p.Elem().Kind() == reflect.Pointer {
		p = p.Elem()
		if p.Type().Elem().Kind() == reflect.Pointer {
			panic("pointer of pointer of pointer is not supported")
		}
		if p.IsNil() {
			p.Set(reflect.New(p.Type().Elem()))
		}
	}
	return p.Interface()
}

// GetType return the underlying type.
func GetType(v any) reflect.Type {
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Pointer {
		return t.Elem()
	}
	return t
}

// IsStringEmpty method tells whether given string is empty or not
func IsStringEmpty(str string) bool {
	return len(strings.TrimSpace(str)) == 0
}

// See 2 (end of page 4) https://www.ietf.org/rfc/rfc2617.txt
// "To receive authorization, the client sends the userid and password,
// separated by a single colon (":") character, within a base64
// encoded string in the credentials."
// It is not meant to be urlencoded.
func basicAuth(username, password string) string {
	auth := username + ":" + password
	return base64.StdEncoding.EncodeToString([]byte(auth))
}

// BasicAuthHeaderValue return the header of basic auth.
func BasicAuthHeaderValue(username, password string) string {
	return "Basic " + basicAuth(username, password)
}

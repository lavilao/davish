package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"davish/internal/apperr"
)

// maxRequest is the largest call accepted: a file write carries its content
// base64, and fs.MaxRead keeps those well under this.
const maxRequest = 32 << 20

// errorType is what a method's last result must be to mean failure.
var errorType = reflect.TypeOf((*error)(nil)).Elem()

// request is one call: the binding's name and its arguments in order.
type request struct {
	Method string            `json:"method"`
	Args   []json.RawMessage `json:"args"`
}

// rpc is the only way into Go: POST {"method":"ListServers","args":[]}.
func (s *Server) rpc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// A cross-site form cannot send this type, so requiring it also keeps
	// another site from driving the app through the session cookie.
	if ct := r.Header.Get("Content-Type"); !isJSON(ct) {
		writeError(w, http.StatusUnsupportedMediaType,
			apperr.New(apperr.InvalidInput, "expected application/json"))
		return
	}
	var req request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest,
			apperr.New(apperr.InvalidInput, "could not read the call: "+err.Error()))
		return
	}
	if req.Method == "" {
		writeError(w, http.StatusBadRequest, apperr.New(apperr.InvalidInput, "no method given"))
		return
	}
	result, err := s.call(req.Method, req.Args)
	if err != nil {
		if !isAppError(err) {
			// The same rule as the desktop's ErrorFormatter: an error
			// without a code is logged here and shown as a plain failure,
			// so no system detail reaches the browser.
			s.log.Warn("unclassified error", "method", req.Method, "err", err)
		}
		writeError(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": result})
}

// call runs the binding named method with args.
func (s *Server) call(method string, args []json.RawMessage) (any, error) {
	if reason, denied := denied[method]; denied {
		return nil, apperr.New(apperr.WebUnavailable, reason)
	}
	fn := reflect.ValueOf(s.opts.App).MethodByName(method)
	if !fn.IsValid() {
		return nil, apperr.New(apperr.NotFound, "no such call: "+method)
	}
	t := fn.Type()
	if t.NumIn() != len(args) {
		return nil, apperr.New(apperr.InvalidInput,
			fmt.Sprintf("%s takes %d arguments, not %d", method, t.NumIn(), len(args)))
	}
	in := make([]reflect.Value, len(args))
	for i, raw := range args {
		v := reflect.New(t.In(i))
		if err := json.Unmarshal(raw, v.Interface()); err != nil {
			return nil, apperr.New(apperr.InvalidInput,
				fmt.Sprintf("%s: argument %d: %v", method, i+1, err))
		}
		in[i] = v.Elem()
	}
	out, err := invoke(method, fn, in)
	if err != nil {
		return nil, err
	}
	return resultOf(out)
}

// invoke calls fn, turning a panic into an error so one broken call cannot
// take the server down.
func invoke(method string, fn reflect.Value, in []reflect.Value) (out []reflect.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("%s: %v", method, r)
		}
	}()
	return fn.Call(in), nil
}

// resultOf turns a method's results into what the browser gets: the value,
// a list of them, or nothing, with a trailing error reported as failure (as
// (T, error) bindings are written).
func resultOf(out []reflect.Value) (any, error) {
	var err error
	if n := len(out); n > 0 && out[n-1].Type() == errorType {
		if last := out[n-1]; !last.IsNil() {
			err = last.Interface().(error)
		}
		out = out[:n-1]
	}
	if err != nil {
		return nil, err
	}
	switch len(out) {
	case 0:
		return nil, nil
	case 1:
		return out[0].Interface(), nil
	default:
		values := make([]any, len(out))
		for i, v := range out {
			values[i] = v.Interface()
		}
		return values, nil
	}
}

// statusFor maps a failure to an HTTP status. The frontend reads the body, so
// this is for anything else looking at the response.
//
// A call that ran and failed answers 200, as the desktop runtime rejects the
// promise and nothing more: "no SSH agent key" or "this needs the desktop
// app" is an answer, and browsers log every 4xx and 5xx response as an error
// in the console. A panic is this server's own bug, not an answer, so it stays
// a 500.
func statusFor(err error) int {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return http.StatusOK
	}
	return http.StatusInternalServerError
}

func isAppError(err error) bool {
	var ae *apperr.Error
	return errors.As(err, &ae)
}

func isJSON(contentType string) bool {
	if len(contentType) < len("application/json") {
		return false
	}
	return contentType[:len("application/json")] == "application/json"
}

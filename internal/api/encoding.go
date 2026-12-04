package api

import (
	"net/http"
	"strings"

	"github.com/rs/zerolog"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	colonyv1 "github.com/hubloo/colony/pkg/gen/colony/v1"
)

const (
	// ContentTypeProtobuf is the media type of a binary protobuf body, which a client may ask for.
	ContentTypeProtobuf = "application/x-protobuf"
	// contentTypeJSON is the media type of a JSON body, the default.
	contentTypeJSON = "application/json"
)

// jsonOptions write the names of the schema and every field, set or not, so that a reader sees
// the zero values too.
var jsonOptions = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

// encoder writes the messages of the API in the encoding the request asks for.
type encoder struct {
	log zerolog.Logger
}

// wantsProtobuf tells whether the request asks for binary protobuf rather than JSON.
func wantsProtobuf(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), ContentTypeProtobuf)
}

// message writes msg with the status, in protobuf or JSON.
func (e encoder) message(w http.ResponseWriter, r *http.Request, status int, msg proto.Message) {
	var (
		body []byte
		err  error
	)
	contentType := contentTypeJSON
	if wantsProtobuf(r) {
		contentType = ContentTypeProtobuf
		body, err = proto.Marshal(msg)
	} else {
		body, err = jsonOptions.Marshal(msg)
	}
	if err != nil {
		e.log.Error().Err(err).Msg("encode the answer")
		http.Error(w, "INTERNAL", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	// The body is protobuf or JSON under the Content-Type that says so, never a page to render.
	if _, err := w.Write(body); err != nil { //nolint:gosec // see above
		e.log.Debug().Err(err).Msg("write the answer")
	}
}

// error writes the error of the API with the status, its stable code and a sentence.
func (e encoder) error(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	e.message(w, r, status, &colonyv1.Error{Code: code, Message: message})
}

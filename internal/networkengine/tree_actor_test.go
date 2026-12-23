package networkengine

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// removalActor is a complete actor for a removal.
func removalActor() Actor {
	return Actor{Type: ActorTypeAdmin, ID: testUserUUID(900), Permission: PermissionTreeRemove, RequestID: testNodeUUID(900)}
}

func TestNewTreeEventMetadata_HoldsTheActorAndTheTrimmedReason(t *testing.T) {
	data, err := newTreeEventMetadata(removalActor(), "  asked to leave\n")

	require.NoError(t, err)
	assert.JSONEq(t, `{"actor_type":"admin","actor_id":"`+testUserUUID(900)+`","actor_verified":false,`+
		`"permission":"tree.remove","request_id":"`+testNodeUUID(900)+`","reason":"asked to leave"}`, string(data))
}

func TestNewTreeEventMetadata_LeavesOutABlankReason(t *testing.T) {
	data, err := newTreeEventMetadata(removalActor(), " \t")

	require.NoError(t, err)
	assert.NotContains(t, string(data), "reason")
}

func TestNewTreeEventMetadata_KeepsWhatTheCallerSays(t *testing.T) {
	actor := removalActor()
	actor.Type, actor.Verified, actor.Permission = "service", true, "support.remove"
	actor.ID = "{" + strings.ToUpper(testUserUUID(901)) + "}"

	data, err := newTreeEventMetadata(actor, "")

	require.NoError(t, err)
	assert.JSONEq(t, `{"actor_type":"service","actor_id":"`+testUserUUID(901)+`","actor_verified":true,`+
		`"permission":"support.remove","request_id":"`+testNodeUUID(900)+`"}`, string(data))
}

func TestNewTreeEventMetadata_RefusesAnIncompleteActor(t *testing.T) {
	cases := map[string]struct {
		change func(*Actor)
		reason string
		want   string
	}{
		"no actor":                         {change: func(a *Actor) { *a = Actor{} }, want: "the request has no actor_type"},
		"a blank type":                     {change: func(a *Actor) { a.Type = " " }, want: `the request's actor_type " " is blank`},
		"a padded type":                    {change: func(a *Actor) { a.Type = "admin " }, want: `the request's actor_type "admin " starts or ends with whitespace`},
		"no permission":                    {change: func(a *Actor) { a.Permission = "" }, want: "the request has no permission"},
		"a blank permission":               {change: func(a *Actor) { a.Permission = "\t" }, want: `the request's permission "\t" is blank`},
		"a padded permission":              {change: func(a *Actor) { a.Permission = "\ntree.move" }, want: `the request's permission "\ntree.move" starts or ends with whitespace`},
		"no ID":                            {change: func(a *Actor) { a.ID = "" }, want: `actor_id "" is not a UUID`},
		"an ID that is no UUID":            {change: func(a *Actor) { a.ID = "mike" }, want: `actor_id "mike" is not a UUID`},
		"an ID in stray characters":        {change: func(a *Actor) { a.ID = "1" + a.ID + "2" }, want: `actor_id "1` + testUserUUID(900) + `2" is not a UUID`},
		"a request ID in stray characters": {change: func(a *Actor) { a.RequestID = "1" + a.RequestID + "2" }, want: `request_id "1` + testNodeUUID(900) + `2" is not a UUID`},
		"the nil UUID as the ID":           {change: func(a *Actor) { a.ID = uuid.Nil.String() }, want: "actor_id is the nil UUID"},
		"no request ID":                    {change: func(a *Actor) { a.RequestID = "" }, want: `request_id "" is not a UUID`},
		"a nil request ID":                 {change: func(a *Actor) { a.RequestID = uuid.Nil.String() }, want: "request_id is the nil UUID"},
		"a type not UTF-8":                 {change: func(a *Actor) { a.Type = "caf\xe9" }, want: `the request's actor_type "caf\xe9" is not valid UTF-8`},
		"a permission not UTF-8":           {change: func(a *Actor) { a.Permission = "caf\xe9" }, want: `the request's permission "caf\xe9" is not valid UTF-8`},
		"a reason not UTF-8":               {change: func(*Actor) {}, reason: "caf\xe9", want: `the request's reason "caf\xe9" is not valid UTF-8; nothing was appended`},
		"a reason with a NUL":              {change: func(*Actor) {}, reason: "a\x00b", want: `the request's reason "a\x00b" holds a NUL byte; nothing was appended`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			actor := removalActor()
			tc.change(&actor)

			data, err := newTreeEventMetadata(actor, tc.reason)

			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, data)
		})
	}
}

// SPDX-License-Identifier: Apache-2.0

package provider

// What each resource is. The routes and the names of the fields are the API's own
// (its OpenAPI document); nothing here is made up beside them.

func specs() []spec {
	return []spec{
		{
			name:   "space_settings",
			desc:   "The settings of the Space the provider is set up for. Making this resource adopts the Space as it is and sets what the configuration says; destroying it leaves the Space and its settings alone.",
			single: true,
			fields: []field{
				{tf: "name", api: "name", desc: "The name the Space claimed for its address: 3 to 30 lowercase letters, digits and hyphens. First come, first served.", onUpdate: true, clear: true},
				{tf: "thing_field", api: "thingField", desc: "The field of a message that names the Thing when the sender does not say.", onUpdate: true, clear: true},
				{tf: "time_zone", api: "timeZone", desc: "The Space's time zone, such as Asia/Kolkata. \"Today\" starts at its midnight.", computed: true, onUpdate: true},
				{tf: "lat", api: "place.lat", kind: kNumber, desc: "Where the Space is, for Rules that follow sunrise and sunset. Say it together with lon.", onUpdate: true, clear: true},
				{tf: "lon", api: "place.lon", kind: kNumber, desc: "Where the Space is. Say it together with lat.", onUpdate: true, clear: true},
				{tf: "key", api: "key", desc: "The Space's key: ten letters that never change.", readOnly: true, keep: true},
				{tf: "plan", api: "plan", desc: "The plan of the account the Space belongs to.", readOnly: true},
				{tf: "address", api: "urls.default", desc: "The Space's own address.", readOnly: true, keep: true},
			},
		},
		{
			name: "thing", coll: "/things", id: "name", dryRun: true,
			desc: "A Thing: anything that sends data. Its token is given once, when it is made, and kept in the state.",
			fields: []field{
				{tf: "name", api: "name", desc: "The Thing's name. It is its id and never changes: another name is another Thing.", required: true, replace: true, onCreate: true},
				{tf: "label", api: "label", desc: "A friendly name.", onCreate: true, onUpdate: true, clear: true},
				{tf: "kind", api: "kind", desc: "The id of its kind.", onCreate: true, onUpdate: true, clear: true},
				{tf: "tags", api: "tags", kind: kWords, desc: "Free words to find it by.", computed: true, onCreate: true, onUpdate: true},
				{tf: "parent", api: "parent", desc: "The Thing it is inside: a floor in a building, a sensor on a truck.", onUpdate: true, clear: true},
				{tf: "lat", api: "place.lat", read: "lat", kind: kNumber, desc: "Where it stands, when it does not say so itself. Say it together with lon.", onUpdate: true, clear: true},
				{tf: "lon", api: "place.lon", read: "lon", kind: kNumber, desc: "Where it stands. Say it together with lat.", onUpdate: true, clear: true},
				{tf: "settings", api: "settings", kind: kJSON, desc: "Small facts kept on it, by name: numbers, yes or no, short texts.", computed: true, onUpdate: true},
				{tf: "token", api: "token", desc: "The Thing's token: what it sends with. Given once, when the Thing is made; an imported Thing has none here.", readOnly: true, sensitive: true, keep: true, once: true},
				{tf: "token_prefix", api: "tokenPrefix", desc: "How its token starts, to recognise it.", readOnly: true},
			},
		},
		{
			name: "thing_kind", coll: "/kinds", id: "id", nameField: "name", dryRun: true,
			desc: "A kind of Thing: the Signals every Thing of it sends.",
			fields: []field{
				{tf: "name", api: "name", desc: "The kind's name.", required: true, onCreate: true, onUpdate: true},
				{tf: "picture", api: "picture", desc: "A small picture for it: one emoji.", onCreate: true, onUpdate: true, clear: true},
				{tf: "from_thing", api: "fromThing", desc: "Learn the Signals from this Thing when the kind is made.", replace: true, onCreate: true, silent: true},
				{tf: "signals", api: "signals", kind: kJSON, desc: "The kind's Signals, a list of {name, type, unit, label}; type is number, boolean, text, location or time.", computed: true, onCreate: true, onUpdate: true},
				{tf: "board_id", api: "boardId", desc: "The id of the kind's own Board, when it has one.", readOnly: true},
			},
		},
		{
			name: "thing_group", coll: "/groups", id: "id", nameField: "name", dryRun: true,
			desc: "A group: a saved way to find Things, by kind, by tags, or by whether they are online.",
			fields: []field{
				{tf: "name", api: "name", desc: "The group's name.", required: true, onCreate: true, onUpdate: true},
				{tf: "kind", api: "filter.kind", desc: "Only Things of the kind with this id.", onCreate: true, onUpdate: true},
				{tf: "tags", api: "filter.tags", kind: kWords, desc: "Only Things that have every one of these tags.", onCreate: true, onUpdate: true},
				{tf: "online", api: "filter.online", kind: kBool, desc: "Only Things that are online (true) or are not (false).", onCreate: true, onUpdate: true},
			},
		},
		{
			name: "board", coll: "/boards", id: "id", nameField: "name", dryRun: true,
			desc: "A Board: a screen of live blocks.",
			fields: []field{
				{tf: "name", api: "name", desc: "The Board's name.", required: true, onCreate: true, onUpdate: true},
				{tf: "layout", api: "layout", kind: kJSON, desc: "The Board's blocks, as the API takes them: {blocks: [{id, kind, thing, signal, ...}]}.", computed: true, onCreate: true, onUpdate: true},
			},
		},
		{
			name: "rule", coll: "/rules", id: "id", nameField: "name", dryRun: true,
			desc: "A Rule: When ... Then ... .",
			fields: []field{
				{tf: "name", api: "name", desc: "The Rule's name. Left out, the API names it after its sentence.", computed: true, onCreate: true, onUpdate: true},
				{tf: "definition", api: "definition", kind: kJSON, desc: "The Rule, as the API takes it: {when: [...], then: [...]}.", required: true, onCreate: true, onUpdate: true},
				{tf: "sentence", api: "sentence", desc: "The Rule said in words.", readOnly: true},
			},
		},
		{
			name: "zone", coll: "/zones", id: "id", nameField: "name", dryRun: true,
			desc: "A zone: a place on the map a Rule can watch Things enter and leave.",
			fields: []field{
				{tf: "name", api: "name", desc: "The zone's name.", required: true, onCreate: true, onUpdate: true},
				{tf: "shape", api: "shape", kind: kJSON, desc: "The zone's shape: {type: \"circle\", center: {lat, lon}, radiusM} or {type: \"polygon\", points: [{lat, lon}, ...]}.", required: true, onCreate: true, onUpdate: true},
				{tf: "colour", api: "colour", kind: kWhole, desc: "Which of the theme's colours it is drawn in.", computed: true, onCreate: true, onUpdate: true},
				{tf: "words", api: "words", desc: "The shape said in words.", readOnly: true},
			},
		},
		{
			name: "calculated_signal", coll: "/calculated", id: "id", nameField: "name", dryRun: true,
			desc: "A calculated Signal: a Signal worked out from others by a formula, for one Thing or for every Thing of a kind.",
			fields: []field{
				{tf: "thing", api: "thing", desc: "The Thing it belongs to. Say this or kind.", replace: true, onCreate: true},
				{tf: "kind", api: "kind", desc: "The id of the kind it belongs to. Say this or thing.", replace: true, onCreate: true},
				{tf: "name", api: "name", desc: "The Signal's name.", required: true, replace: true, onCreate: true},
				{tf: "label", api: "label", desc: "A friendly name.", onCreate: true, onUpdate: true, clear: true},
				{tf: "unit", api: "unit", desc: "Its unit.", onCreate: true, onUpdate: true, clear: true},
				{tf: "formula", api: "formula", desc: "The formula, such as round([temp] * 1.8 + 32, 1).", required: true, onCreate: true, onUpdate: true},
				{tf: "sentence", api: "sentence", desc: "The formula said in words.", readOnly: true},
				{tf: "type", api: "type", desc: "What it gives: number or boolean.", readOnly: true},
			},
		},
		{
			name: "page", coll: "/pages", id: "id", nameField: "path", dryRun: true,
			desc: "A Page: a site on the Space's own address. A draft until it is published.",
			fields: []field{
				{tf: "name", api: "name", desc: "The Page's name.", required: true, onCreate: true, onUpdate: true},
				{tf: "path", api: "path", desc: "The word in its address.", required: true, onCreate: true, onUpdate: true},
				{tf: "content", api: "content", kind: kJSON, desc: "The Page's sections, as the API takes them: {sections: [{id, kind, ...}]}.", computed: true, onCreate: true, onUpdate: true},
				{tf: "private", api: "private", kind: kBool, desc: "Only for people who sign in on the Space's Pages.", computed: true, onCreate: true, onUpdate: true},
				{tf: "published", api: "published", kind: kBool, desc: "Whether visitors can open it.", computed: true, via: "publish"},
				{tf: "url", api: "url", desc: "The Page's address.", readOnly: true},
			},
		},
		{
			name: "secret", coll: "/secrets", id: "id", nameField: "name", dryRun: true,
			desc: "A secret of the Space, such as a chat's address a Rule sends to. Write-only: the API never gives the value back, so it is never read. It is kept in the state as a sensitive value; a new value replaces the old one in place.",
			fields: []field{
				{tf: "name", api: "name", desc: "The secret's name: what a Rule calls it by.", required: true, replace: true, onCreate: true},
				{tf: "kind", api: "kind", desc: "What it is for: slack, teams, discord, telegram or other.", required: true, replace: true, onCreate: true},
				{tf: "value", api: "value", desc: "The secret itself. Never read back.", required: true, sensitive: true, onCreate: true, onUpdate: true, silent: true},
			},
		},
		{
			name: "api_key", coll: "/keys", id: "id", nameField: "name", readByList: true, dryRun: true,
			desc: "An API key of the Space. Its value is given once, when it is made, and kept in the state as a sensitive value.",
			fields: []field{
				{tf: "name", api: "name", desc: "What the key is for.", required: true, replace: true, onCreate: true},
				{tf: "scopes", api: "scopes", kind: kWords, desc: "What the key may do, such as things:read and messages:write.", required: true, replace: true, onCreate: true},
				{tf: "allow", api: "allow", kind: kWords, desc: "Addresses and ranges the key works from. Empty: anywhere.", computed: true, onCreate: true, onUpdate: true},
				{tf: "secret", api: "secret", desc: "The key itself. Given once, when it is made; an imported key has none here.", readOnly: true, sensitive: true, keep: true, once: true},
				{tf: "prefix", api: "prefix", desc: "How the key starts, to recognise it.", readOnly: true, keep: true},
			},
		},
		{
			name: "member", coll: "/members", id: "userId", dryRun: true,
			desc: "A member: a person who is already known to Boodskap, given a role in the Space. Someone new is invited with a link in the app.",
			fields: []field{
				{tf: "user_id", api: "userId", desc: "The person's id.", required: true, replace: true, onCreate: true},
				{tf: "role", api: "role", desc: "builder, operator or viewer.", computed: true, onCreate: true, onUpdate: true},
				{tf: "role_id", api: "roleId", desc: "The id of one of the Space's own roles, in place of a built-in one.", onCreate: true, onUpdate: true},
			},
		},
	}
}

package receipt

import "time"

// Rights is the answer of Chmod, Chown and Chgrp. The resource stands in Rest, under the name
// of the operation.
type Rights struct {
	Mode  *uint16        `shamir:"mode"`
	Owner *uint64        `shamir:"owner"`
	Group *uint64        `shamir:"group"`
	Rest  map[string]any `shamir:",rest"`
}

// AccessTree is the answer of AccessTree.
type AccessTree struct {
	Tree struct {
		Resources  AccessNode   `shamir:"resources"`
		Functions  []AccessNode `shamir:"functions"`
		Principals struct {
			Users  []Principal   `shamir:"users"`
			Groups []AccessGroup `shamir:"groups"`
		} `shamir:"principals"`
	} `shamir:"access_tree"`
}

// AccessNode is a thing that has an owner and rights.
type AccessNode struct {
	Name      string       `shamir:"name"`
	Kind      string       `shamir:"kind"`
	Owner     uint64       `shamir:"owner"`
	OwnerName string       `shamir:"owner_name,nullzero"`
	Group     *uint64      `shamir:"group"`
	GroupName string       `shamir:"group_name,nullzero"`
	Mode      uint32       `shamir:"mode"`
	SetUID    bool         `shamir:"setuid"`
	Children  []AccessNode `shamir:"children"`
	Builtin   bool         `shamir:"builtin,nullzero"`
}

// Principal is a user by number and name.
type Principal struct {
	ID   uint64 `shamir:"id"`
	Name string `shamir:"name"`
}

// AccessGroup is a group with its members.
type AccessGroup struct {
	ID      uint64      `shamir:"id"`
	Name    string      `shamir:"name"`
	Members []Principal `shamir:"members"`
}

// Users is the answer of ListUsers.
type Users struct {
	Users []User `shamir:"users"`
}

// User is an account. ID is the number that Chown and the groups take.
type User struct {
	Name      string `shamir:"name"`
	ID        uint64 `shamir:"principal64"`
	Superuser bool   `shamir:"superuser"`
	Database  string `shamir:"database,nullzero"`
}

// UserCreated is the reply to CreateScramUserRequest. ID is not the number that Chown and the
// groups take: that is User.ID.
type UserCreated struct {
	Name string `shamir:"name"`
	ID   []byte `shamir:"user_id"`
}

// Privilege is the reply to GrantSuperuserRequest, RevokeSuperuserRequest and those about a
// replicator. On says whether the user has the right now.
type Privilege struct {
	User string `shamir:"user"`
	On   bool   `shamir:"on"`
}

// SessionsEnded is the reply to LogoutRequest, LogoutEverywhereRequest, KickSessionRequest and
// KickAllSessionsRequest: how many sessions have ended.
type SessionsEnded struct {
	Count uint32 `shamir:"count"`
}

// AuthKeys is the reply to ListAuthKeysRequest.
type AuthKeys struct {
	Keys []AuthKey `shamir:"keys"`
}

// AuthKeyEnrollmentChallenge is the challenge reply used by Client.EnrollKey.
type AuthKeyEnrollmentChallenge struct {
	ChallengeID string    `shamir:"challenge_id"`
	Nonce       []byte    `shamir:"nonce"`
	ExpiresAt   time.Time `shamir:"expires_at_ns"`
}

// AuthKeyRevoked is the reply to admin.RevokeAuthKeyRequest.
type AuthKeyRevoked struct {
	KeyID string `shamir:"kid"`
}

// AuthKeyAdded is the reply used by Client.EnrollKey.
type AuthKeyAdded struct {
	Key AuthKey `shamir:"key"`
}

// AuthKey is a login key as the server lists it: with its public half only. Its timestamps are
// decoded from Unix nanoseconds to UTC time.Time values.
type AuthKey struct {
	ID          string `shamir:"kid"`
	Algorithm   string `shamir:"algorithm"`
	PublicKey   []byte `shamir:"public_key"`
	Fingerprint string `shamir:"fingerprint"`
	Label       string `shamir:"label"`
	// CreatedAt is when the key was enrolled, decoded from Unix nanoseconds.
	CreatedAt time.Time `shamir:"created_at_ns"`
	// RevokedAt is nil for a key that is in use.
	RevokedAt         *time.Time `shamir:"revoked_at_ns"`
	CredentialVersion uint64     `shamir:"credential_version"`
}

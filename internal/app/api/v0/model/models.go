package model

type Error struct {
	Code    int    `json:"Code"`
	Message string `json:"Message"`
}

type Settings struct {
	MailEnabled               bool                   `json:"MailEnabled"`
	MailLinkOnly              bool                   `json:"MailLinkOnly"`
	PersistentConfigSupported bool                   `json:"PersistentConfigSupported"`
	SelfProvisioning          bool                   `json:"SelfProvisioning"`
	EditableKeys              bool                   `json:"EditableKeys"`
	ApiAdminOnly              bool                   `json:"ApiAdminOnly"`
	WebAuthnEnabled           bool                   `json:"WebAuthnEnabled"`
	MinPasswordLength         int                    `json:"MinPasswordLength"`
	AvailableBackends         []SettingsBackendNames `json:"AvailableBackends"`
	LoginFormVisible          bool                   `json:"LoginFormVisible"`
	CreateDefaultPeer         bool                   `json:"CreateDefaultPeer"`
}

type SettingsBackendNames struct {
	Id   string `json:"Id"`
	Name string `json:"Name"`
	Type string `json:"Type"`
}

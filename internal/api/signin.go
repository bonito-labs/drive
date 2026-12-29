package api

import "time"

// SignInLink signs one browser or computer in as the person who made it, once.
type SignInLink struct {
	URL     string    `json:"url"`
	Expires time.Time `json:"expires"`
}

// DeviceStart is what a computer gets when it asks to sign in.
type DeviceStart struct {
	DeviceCode string    `json:"device_code"` // secret; asks for the token
	UserCode   string    `json:"user_code"`   // shown to the person, who approves it elsewhere
	URL        string    `json:"url"`         // where to approve it
	Expires    time.Time `json:"expires"`
	Interval   int       `json:"interval"` // seconds between questions
}

// DeviceRequest is what a person sees before letting a computer in.
type DeviceRequest struct {
	Label   string    `json:"label"`
	Address string    `json:"address"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
}

// InvitePreview says what an invite offers without spending it.
type InvitePreview struct {
	Drive  string `json:"drive"`
	Role   Role   `json:"role"`
	By     string `json:"by"`
	Server string `json:"server"`
}

// Joined answers someone who used an invite.
type Joined struct {
	Drive DriveInfo `json:"drive"`
	Token *NewToken `json:"token,omitempty"` // for the computer that joined; not sent to browsers
}

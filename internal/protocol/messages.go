package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"pc-share/internal/winapi"
)

type Envelope struct {
	Type    string          `json:"type"`
	ReqID   string          `json:"reqId,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type AuthChallenge struct {
	Nonce       string           `json:"nonce"`
	DeviceID    string           `json:"deviceId"`
	DeviceName  string           `json:"deviceName"`
	Fingerprint string           `json:"fingerprint"`
	Monitors    []winapi.Monitor `json:"monitors"`
}

type AuthResponse struct {
	DeviceID       string `json:"deviceId"`
	DeviceName     string `json:"deviceName"`
	Fingerprint    string `json:"fingerprint"`
	HMAC           string `json:"hmac"`
	RequestControl bool   `json:"requestControl"`
}

type Capabilities struct {
	CanControl     bool   `json:"canControl"`
	CanClipboard   bool   `json:"canClipboard"`
	CanFiles       bool   `json:"canFiles"`
	FileAccessMode string `json:"fileAccessMode"` // "drop_only", "folders", "full"
	CanMic         bool   `json:"canMic"`
	CanCamera      bool   `json:"canCamera"`
	ReceiveFolder  string `json:"receiveFolder"`
}

type AuthResult struct {
	OK              bool             `json:"ok"`
	Trusted         bool             `json:"trusted"`
	PendingApproval bool             `json:"pendingApproval,omitempty"`
	Error           string           `json:"error,omitempty"`
	SessionToken    string           `json:"sessionToken,omitempty"`
	UDPPort         int              `json:"udpPort,omitempty"`
	MediaSessionID  uint32           `json:"mediaSessionId,omitempty"`
	Monitors        []winapi.Monitor `json:"monitors,omitempty"`
	Capabilities    Capabilities     `json:"capabilities"`
}

type StreamConfig struct {
	Streaming     bool   `json:"streaming"`
	MonitorIndex  int    `json:"monitorIndex"`
	Quality       int    `json:"quality"`
	FPS           int    `json:"fps"`
	ScalePct      int    `json:"scalePct"` // 50, 75, 100
	Codec         string `json:"codec,omitempty"`       // "h264" or "mjpeg"
	BitrateKbps   int    `json:"bitrateKbps,omitempty"` // target H.264 bitrate in kbps (e.g. 1500..12000)
	ForceKeyframe bool   `json:"forceKeyframe"`
}

type MouseRelMsg struct {
	DX int `json:"dx"`
	DY int `json:"dy"`
}

type StreamStatusMsg struct {
	Status  string `json:"status"` // "ok" or "unavailable"
	Message string `json:"message,omitempty"`
}

type AudioConfig struct {
	Enabled bool `json:"enabled"`
}

type ControlStateMsg struct {
	Allowed bool   `json:"allowed"`
	Message string `json:"message,omitempty"`
}

type MouseMoveMsg struct {
	NX float64 `json:"nx"`
	NY float64 `json:"ny"`
}

type MouseBtnMsg struct {
	NX     float64 `json:"nx"`
	NY     float64 `json:"ny"`
	Button int     `json:"button"`
	Down   bool    `json:"down"`
}

type MouseWheelMsg struct {
	DX int `json:"dx"`
	DY int `json:"dy"`
}

type KeyMsg struct {
	Code string `json:"code"`
	Down bool   `json:"down"`
}

type ComboMsg struct {
	Codes []string `json:"codes"`
}

type TextMsg struct {
	Text string `json:"text"`
}

type ClipboardMsg struct {
	Kind       string `json:"kind"` // "text" or "image"
	Text       string `json:"text,omitempty"`
	PNGBase64  string `json:"pngBase64,omitempty"`
	Hash       string `json:"hash"`
	FromDevice string `json:"fromDevice"`
	Timestamp  int64  `json:"timestamp"`
}

type FSListReq struct {
	Path string `json:"path"`
}

type FSEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

type FSShortcut struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type FSListResp struct {
	Path      string       `json:"path"`
	Parent    string       `json:"parent"`
	Entries   []FSEntry    `json:"entries"`
	Shortcuts []FSShortcut `json:"shortcuts,omitempty"`
	Error     string       `json:"error,omitempty"`
}

type FSMkdirReq struct {
	Path string `json:"path"`
}

type FSMkdirResp struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type PingMsg struct {
	ClientTime int64 `json:"clientTime"`
}

type ApprovalRequest struct {
	ID          string `json:"id"`
	DeviceID    string `json:"deviceId"`
	DeviceName  string `json:"deviceName"`
	RemoteIP    string `json:"remoteIp"`
	Fingerprint string `json:"fingerprint"`
	ShortFP     string `json:"shortFingerprint"`
}

type FileReceivedEvent struct {
	FileName   string `json:"fileName"`
	SavedPath  string `json:"savedPath"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	FromDevice string `json:"fromDevice"`
}

type TransferOfferRequest struct {
	ID         string `json:"id"`
	TransferID string `json:"transferId"`
	FileName   string `json:"fileName"`
	TotalSize  int64  `json:"totalSize"`
	FromDevice string `json:"fromDevice"`
	RemoteIP   string `json:"remoteIp"`
}

func ComputeAuthHMAC(pin, nonce, serverFingerprint, clientDeviceID string) string {
	mac := hmac.New(sha256.New, []byte(pin))
	mac.Write([]byte(nonce))
	mac.Write([]byte("|"))
	mac.Write([]byte(serverFingerprint))
	mac.Write([]byte("|"))
	mac.Write([]byte(clientDeviceID))
	return hex.EncodeToString(mac.Sum(nil))
}

func VerifyAuthHMAC(pin, nonce, serverFingerprint, clientDeviceID, provided string) bool {
	expected := ComputeAuthHMAC(pin, nonce, serverFingerprint, clientDeviceID)
	return hmac.Equal([]byte(expected), []byte(provided))
}

func MarshalEnvelope(msgType, reqID string, payload any) ([]byte, error) {
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return json.Marshal(Envelope{
		Type:    msgType,
		ReqID:   reqID,
		Payload: raw,
	})
}

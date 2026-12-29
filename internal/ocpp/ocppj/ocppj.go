// Package ocppj is the OCPP-J 1.6 wire format both ends of a charger's link
// speak: the central system (the charger driver) and the simulated charge
// point (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM,
// DEC-SIMULATORS-SPEAK-DEVICE-INTERFACE). It reads leniently: an unknown
// field is ignored, a field of the wrong type is left at its zero value, and
// a frame that cannot be read is an error, never a panic.
package ocppj

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Subprotocol is the WebSocket subprotocol of OCPP-J 1.6.
const Subprotocol = "ocpp1.6"

// The message types of an OCPP-J frame.
const (
	Call       = 2
	CallResult = 3
	CallError  = 4
)

// The CallError codes this system sends or reads.
const (
	NotImplemented     = "NotImplemented"
	NotSupported       = "NotSupported"
	FormationViolation = "FormationViolation"
	ProtocolError      = "ProtocolError"
	InternalError      = "InternalError"
)

// Message is one frame.
type Message struct {
	Type   int
	ID     string
	Action string // a call's
	// Payload is a call's or a result's payload.
	Payload json.RawMessage
	// Code and Description are an error's.
	Code, Description string
}

// Parse reads one frame. On an error the message still carries the type and
// id where they were read, so a malformed call can be answered.
func Parse(b []byte) (Message, error) {
	var m Message
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		return m, fmt.Errorf("not a JSON array: %w", err)
	}
	if len(arr) < 3 {
		return m, errors.New("a frame has at least three elements")
	}
	var t Num
	_ = json.Unmarshal(arr[0], &t)
	m.Type = int(t)
	m.ID = text(arr[1])
	if m.ID == "" {
		return m, errors.New("the frame has no message id")
	}
	switch m.Type {
	case Call:
		m.Action = text(arr[2])
		if m.Action == "" {
			return m, errors.New("the call names no action")
		}
		m.Payload = json.RawMessage("{}")
		if len(arr) > 3 {
			m.Payload = arr[3]
		}
	case CallResult:
		m.Payload = arr[2]
	case CallError:
		m.Code = text(arr[2])
		if len(arr) > 3 {
			m.Description = text(arr[3])
		}
	default:
		return m, fmt.Errorf("unknown message type %d", m.Type)
	}
	return m, nil
}

// text is a JSON string, or a number as text; empty for anything else.
func text(r json.RawMessage) string {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(r, &n) == nil {
		return n.String()
	}
	return ""
}

// EncodeCall is the frame [2, id, action, payload].
func EncodeCall(id, action string, payload any) ([]byte, error) {
	if payload == nil {
		payload = struct{}{}
	}
	return json.Marshal([]any{Call, id, action, payload})
}

// EncodeResult is the frame [3, id, payload].
func EncodeResult(id string, payload any) ([]byte, error) {
	if payload == nil {
		payload = struct{}{}
	}
	return json.Marshal([]any{CallResult, id, payload})
}

// EncodeError is the frame [4, id, code, description, {}].
func EncodeError(id, code, desc string) []byte {
	b, _ := json.Marshal([]any{CallError, id, code, desc, struct{}{}})
	return b
}

// Decode reads a payload leniently: unknown fields are ignored and a field of
// the wrong type is left at its zero value; only a payload that is not a JSON
// object is an error.
func Decode(raw json.RawMessage, v any) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("the payload is not a JSON object: %w", err)
	}
	err := json.Unmarshal(raw, v)
	var te *json.UnmarshalTypeError
	if err != nil && !errors.As(err, &te) {
		return err
	}
	return nil
}

// Num is a number that a charger may also send quoted; anything that is not a
// finite number reads as zero.
type Num float64

// UnmarshalJSON reads a number, quoted or not.
func (n *Num) UnmarshalJSON(b []byte) error {
	if v, ok := number(b); ok {
		*n = Num(v)
	}
	return nil
}

// Value is a sampled meter value: Valid only for a finite number.
type Value struct {
	V     float64
	Valid bool
}

// UnmarshalJSON reads a sampled value, quoted or not; anything that is not a
// finite number is not valid.
func (v *Value) UnmarshalJSON(b []byte) error {
	f, ok := number(b)
	*v = Value{V: f, Valid: ok}
	return nil
}

// MarshalJSON writes the value as OCPP does: a decimal string.
func (v Value) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatFloat(v.V, 'f', -1, 64))
}

// V is a valid value.
func V(f float64) Value { return Value{V: f, Valid: true} }

func number(b []byte) (float64, bool) {
	s := strings.TrimSpace(string(b))
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if json.Unmarshal(b, &str) != nil {
			return 0, false
		}
		s = strings.TrimSpace(str)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// Time is a timestamp as OCPP writes it: UTC, to the second.
func Time(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// ParseTime reads a timestamp a charger sent; false where it is not one.
func ParseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// The actions this system and the simulated charge point use.
const (
	BootNotification       = "BootNotification"
	Heartbeat              = "Heartbeat"
	StatusNotification     = "StatusNotification"
	Authorize              = "Authorize"
	StartTransaction       = "StartTransaction"
	StopTransaction        = "StopTransaction"
	MeterValues            = "MeterValues"
	ChangeConfiguration    = "ChangeConfiguration"
	GetConfiguration       = "GetConfiguration"
	TriggerMessage         = "TriggerMessage"
	SetChargingProfile     = "SetChargingProfile"
	ClearChargingProfile   = "ClearChargingProfile"
	RemoteStartTransaction = "RemoteStartTransaction"
	RemoteStopTransaction  = "RemoteStopTransaction"
)

// BootNotificationReq is a charger's boot notification.
type BootNotificationReq struct {
	ChargePointVendor       string `json:"chargePointVendor"`
	ChargePointModel        string `json:"chargePointModel"`
	ChargePointSerialNumber string `json:"chargePointSerialNumber,omitempty"`
	FirmwareVersion         string `json:"firmwareVersion,omitempty"`
}

// BootNotificationConf answers it, setting the charger's clock and how often
// it sends a heartbeat.
type BootNotificationConf struct {
	Status      string `json:"status"`
	CurrentTime string `json:"currentTime"`
	Interval    int    `json:"interval"`
}

// HeartbeatConf answers a heartbeat, setting the charger's clock.
type HeartbeatConf struct {
	CurrentTime string `json:"currentTime"`
}

// StatusNotificationReq is a connector's status.
type StatusNotificationReq struct {
	ConnectorID Num    `json:"connectorId"`
	ErrorCode   string `json:"errorCode"`
	Status      string `json:"status"`
	Timestamp   string `json:"timestamp,omitempty"`
}

// IDTagInfo is an authorisation's status.
type IDTagInfo struct {
	Status string `json:"status"`
}

// AuthorizeConf answers an authorisation.
type AuthorizeConf struct {
	IDTagInfo IDTagInfo `json:"idTagInfo"`
}

// StartTransactionReq is a transaction's start.
type StartTransactionReq struct {
	ConnectorID Num    `json:"connectorId"`
	IDTag       string `json:"idTag"`
	MeterStart  Num    `json:"meterStart"`
	Timestamp   string `json:"timestamp"`
}

// StartTransactionConf answers it with the transaction's id.
type StartTransactionConf struct {
	IDTagInfo     IDTagInfo `json:"idTagInfo"`
	TransactionID int       `json:"transactionId"`
}

// StopTransactionReq is a transaction's stop.
type StopTransactionReq struct {
	TransactionID Num    `json:"transactionId"`
	MeterStop     Num    `json:"meterStop"`
	Timestamp     string `json:"timestamp"`
	Reason        string `json:"reason,omitempty"`
}

// SampledValue is one sampled measurement.
type SampledValue struct {
	Value     Value  `json:"value"`
	Measurand string `json:"measurand,omitempty"`
	Unit      string `json:"unit,omitempty"`
	// Phase is the phase it was sampled on, empty for the total.
	Phase string `json:"phase,omitempty"`
}

// MeterValue is the values sampled at one time.
type MeterValue struct {
	Timestamp    string         `json:"timestamp"`
	SampledValue []SampledValue `json:"sampledValue"`
}

// MeterValuesReq is a connector's sampled values.
type MeterValuesReq struct {
	ConnectorID   Num          `json:"connectorId"`
	TransactionID *Num         `json:"transactionId,omitempty"`
	MeterValue    []MeterValue `json:"meterValue"`
}

// The measurands read.
const (
	Energy  = "Energy.Active.Import.Register"
	Power   = "Power.Active.Import"
	Current = "Current.Import"
	// Offered is the current the charger offers the vehicle: its own applied
	// limit.
	Offered = "Current.Offered"
	Voltage = "Voltage"
)

// ChangeConfigurationReq sets one configuration key.
type ChangeConfigurationReq struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// StatusConf is an answer carrying only a status.
type StatusConf struct {
	Status string `json:"status"`
}

// TriggerMessageReq asks the charger to send a message now.
type TriggerMessageReq struct {
	RequestedMessage string `json:"requestedMessage"`
	ConnectorID      *int   `json:"connectorId,omitempty"`
}

// ChargingSchedulePeriod is one period of a schedule.
type ChargingSchedulePeriod struct {
	StartPeriod int     `json:"startPeriod"`
	Limit       float64 `json:"limit"`
	// NumberPhases is how many phases the limit is for; zero is not stated.
	NumberPhases int `json:"numberPhases,omitempty"`
}

// ChargingSchedule is a profile's schedule.
type ChargingSchedule struct {
	Duration               *int                     `json:"duration,omitempty"`
	StartSchedule          string                   `json:"startSchedule,omitempty"`
	ChargingRateUnit       string                   `json:"chargingRateUnit"`
	ChargingSchedulePeriod []ChargingSchedulePeriod `json:"chargingSchedulePeriod"`
}

// ChargingProfile is a charging profile.
type ChargingProfile struct {
	ChargingProfileID      int              `json:"chargingProfileId"`
	StackLevel             int              `json:"stackLevel"`
	ChargingProfilePurpose string           `json:"chargingProfilePurpose"`
	ChargingProfileKind    string           `json:"chargingProfileKind"`
	ChargingSchedule       ChargingSchedule `json:"chargingSchedule"`
}

// The profile purposes and kinds used.
const (
	TxDefaultProfile = "TxDefaultProfile"
	TxProfile        = "TxProfile"
	Absolute         = "Absolute"
	Relative         = "Relative"
)

// SetChargingProfileReq installs a profile on a connector.
type SetChargingProfileReq struct {
	ConnectorID        int             `json:"connectorId"`
	CsChargingProfiles ChargingProfile `json:"csChargingProfiles"`
}

// ClearChargingProfileReq clears the profiles it names.
type ClearChargingProfileReq struct {
	ID                     *int   `json:"id,omitempty"`
	ConnectorID            *int   `json:"connectorId,omitempty"`
	ChargingProfilePurpose string `json:"chargingProfilePurpose,omitempty"`
	StackLevel             *int   `json:"stackLevel,omitempty"`
}

// The configuration keys used, as OCPP 1.6 names them (§9.1 core profile).
const (
	MeterValueSampleInterval = "MeterValueSampleInterval"
	MeterValuesSampledData   = "MeterValuesSampledData"
	NumberOfConnectors       = "NumberOfConnectors"
	// ChargeProfileMaxStackLevel is the highest stack level the charger takes
	// a charging profile at (§9.4 smart charging profile).
	ChargeProfileMaxStackLevel = "ChargeProfileMaxStackLevel"
)

// GetConfigurationReq asks for the values of the configuration keys it names.
type GetConfigurationReq struct {
	Key []string `json:"key,omitempty"`
}

// KeyValue is one configuration key's value.
type KeyValue struct {
	Key      string  `json:"key"`
	Readonly bool    `json:"readonly"`
	Value    *string `json:"value,omitempty"`
}

// GetConfigurationConf answers it: the keys it knows, and those it does not.
type GetConfigurationConf struct {
	ConfigurationKey []KeyValue `json:"configurationKey,omitempty"`
	UnknownKey       []string   `json:"unknownKey,omitempty"`
}

// RemoteStartTransactionReq starts a transaction.
type RemoteStartTransactionReq struct {
	ConnectorID *int   `json:"connectorId,omitempty"`
	IDTag       string `json:"idTag"`
}

// RemoteStopTransactionReq stops a transaction.
type RemoteStopTransactionReq struct {
	TransactionID int `json:"transactionId"`
}

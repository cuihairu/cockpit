package protocol

import (
	"encoding/json"
	"io"

	"github.com/gorilla/websocket"
)

// Codec is the message codec.
type Codec struct{}

// NewCodec creates a codec.
func NewCodec() *Codec {
	return &Codec{}
}

// Encode serializes a message to JSON.
func (c *Codec) Encode(msg *Message) ([]byte, error) {
	return json.Marshal(msg)
}

// Decode deserializes a message from JSON.
func (c *Codec) Decode(data []byte) (*Message, error) {
	var msg Message
	err := json.Unmarshal(data, &msg)
	return &msg, err
}

// WriteMessage writes a message to a WebSocket connection.
func (c *Codec) WriteMessage(conn *websocket.Conn, msg *Message) error {
	data, err := c.Encode(msg)
	if err != nil {
		return err
	}
	return conn.WriteMessage(websocket.TextMessage, data)
}

// ReadMessage reads a message from a WebSocket connection.
func (c *Codec) ReadMessage(conn *websocket.Conn) (*Message, error) {
	_, data, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	return c.Decode(data)
}

// WriteMessageV2 writes a message (accepts any writer interface).
func WriteMessage(w io.Writer, msg *Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// ReadMessageV2 reads a message (accepts any reader interface).
func ReadMessage(r io.Reader) (*Message, error) {
	decoder := json.NewDecoder(r)
	var msg Message
	err := decoder.Decode(&msg)
	return &msg, err
}

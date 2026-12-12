// Package kafka implements a lightweight TCP Kafka producer speaking the Kafka wire protocol.
package kafka

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	apiKeyProduce     int16 = 0
	apiVersionProduce int16 = 0
)

type Config struct {
	Brokers  []string
	ClientID string
	Timeout  time.Duration
}

func DefaultConfig() Config {
	raw := os.Getenv("KAFKA_BROKERS")
	if raw == "" {
		raw = "localhost:9092"
	}
	parts := strings.Split(raw, ",")
	brokers := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			brokers = append(brokers, trimmed)
		}
	}
	return Config{
		Brokers:  brokers,
		ClientID: "stylehome-bff",
		Timeout:  5 * time.Second,
	}
}

// Producer publishes records to a Kafka broker over TCP using Produce API v0.
type Producer struct {
	brokers  []string
	clientID string
	timeout  time.Duration
	corrID   atomic.Int32
	mu       sync.Mutex
	conn     net.Conn
}

func NewProducer(cfg Config) *Producer {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	clientID := cfg.ClientID
	if clientID == "" {
		clientID = "stylehome-bff"
	}
	return &Producer{
		brokers:  cfg.Brokers,
		clientID: clientID,
		timeout:  timeout,
	}
}

// Publish sends a single keyed message to partition 0 of the given Kafka topic.
func (p *Producer) Publish(ctx context.Context, topic string, key string, payload []byte) error {
	if len(p.brokers) == 0 {
		return errors.New("no kafka brokers configured")
	}

	frame := EncodeProduceRequest(p.corrID.Add(1), p.clientID, topic, 0, []byte(key), payload, 5000)

	p.mu.Lock()
	defer p.mu.Unlock()

	conn, err := p.ensureConn(ctx)
	if err != nil {
		return err
	}

	deadline := time.Now().Add(p.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	if _, err := conn.Write(frame); err != nil {
		p.resetConnLocked()
		return fmt.Errorf("kafka write: %w", err)
	}

	var respSize int32
	if err := binary.Read(conn, binary.BigEndian, &respSize); err != nil {
		p.resetConnLocked()
		return fmt.Errorf("kafka read response size: %w", err)
	}
	if respSize < 4 || respSize > 16*1024*1024 {
		p.resetConnLocked()
		return fmt.Errorf("invalid kafka response size: %d", respSize)
	}

	resp := make([]byte, respSize)
	if _, err := io.ReadFull(conn, resp); err != nil {
		p.resetConnLocked()
		return fmt.Errorf("kafka read response body: %w", err)
	}

	return ParseProduceResponse(resp)
}

// Healthy checks whether at least one configured Kafka broker accepts TCP connections.
func (p *Producer) Healthy(ctx context.Context) bool {
	if p == nil || len(p.brokers) == 0 {
		return false
	}
	dialer := net.Dialer{Timeout: 1 * time.Second}
	for _, broker := range p.brokers {
		conn, err := dialer.DialContext(ctx, "tcp", broker)
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// Close closes any active broker TCP connection.
func (p *Producer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		err := p.conn.Close()
		p.conn = nil
		return err
	}
	return nil
}

func (p *Producer) ensureConn(ctx context.Context) (net.Conn, error) {
	if p.conn != nil {
		return p.conn, nil
	}
	dialer := net.Dialer{Timeout: p.timeout}
	var lastErr error
	for _, broker := range p.brokers {
		conn, err := dialer.DialContext(ctx, "tcp", broker)
		if err == nil {
			p.conn = conn
			return conn, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("dial kafka brokers %v: %w", p.brokers, lastErr)
}

func (p *Producer) resetConnLocked() {
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn = nil
	}
}

// EncodeProduceRequest encodes a Kafka ProduceRequest v0 frame with a MessageSet v0 payload.
func EncodeProduceRequest(corrID int32, clientID, topic string, partition int32, key, value []byte, timeoutMs int32) []byte {
	msgBody := new(bytes.Buffer)
	msgBody.WriteByte(0) // magic byte v0
	msgBody.WriteByte(0) // attributes (no compression)
	writeKafkaBytes(msgBody, key)
	writeKafkaBytes(msgBody, value)

	crc := crc32.ChecksumIEEE(msgBody.Bytes())
	msg := new(bytes.Buffer)
	_ = binary.Write(msg, binary.BigEndian, crc)
	msg.Write(msgBody.Bytes())

	msgSet := new(bytes.Buffer)
	_ = binary.Write(msgSet, binary.BigEndian, int64(0)) // offset
	_ = binary.Write(msgSet, binary.BigEndian, int32(msg.Len()))
	msgSet.Write(msg.Bytes())

	body := new(bytes.Buffer)
	_ = binary.Write(body, binary.BigEndian, apiKeyProduce)
	_ = binary.Write(body, binary.BigEndian, apiVersionProduce)
	_ = binary.Write(body, binary.BigEndian, corrID)
	writeKafkaString(body, clientID)

	_ = binary.Write(body, binary.BigEndian, int16(1)) // required_acks = 1 (leader)
	_ = binary.Write(body, binary.BigEndian, timeoutMs)
	_ = binary.Write(body, binary.BigEndian, int32(1)) // topic count
	writeKafkaString(body, topic)
	_ = binary.Write(body, binary.BigEndian, int32(1)) // partition count
	_ = binary.Write(body, binary.BigEndian, partition)
	_ = binary.Write(body, binary.BigEndian, int32(msgSet.Len()))
	body.Write(msgSet.Bytes())

	frame := new(bytes.Buffer)
	_ = binary.Write(frame, binary.BigEndian, int32(body.Len()))
	frame.Write(body.Bytes())
	return frame.Bytes()
}

// ParseProduceResponse inspects a Kafka ProduceResponse v0 payload and returns an error if the broker returned a non-zero error code.
func ParseProduceResponse(resp []byte) error {
	r := bytes.NewReader(resp)
	var corrID int32
	if err := binary.Read(r, binary.BigEndian, &corrID); err != nil {
		return fmt.Errorf("kafka response header: %w", err)
	}
	var topicCount int32
	if err := binary.Read(r, binary.BigEndian, &topicCount); err != nil {
		return fmt.Errorf("kafka topic count: %w", err)
	}
	for i := int32(0); i < topicCount; i++ {
		var topicLen int16
		if err := binary.Read(r, binary.BigEndian, &topicLen); err != nil {
			return fmt.Errorf("kafka topic length: %w", err)
		}
		if _, err := io.CopyN(io.Discard, r, int64(topicLen)); err != nil {
			return fmt.Errorf("kafka topic name: %w", err)
		}
		var partCount int32
		if err := binary.Read(r, binary.BigEndian, &partCount); err != nil {
			return fmt.Errorf("kafka partition count: %w", err)
		}
		for j := int32(0); j < partCount; j++ {
			var partition int32
			var errCode int16
			var offset int64
			if err := binary.Read(r, binary.BigEndian, &partition); err != nil {
				return fmt.Errorf("kafka partition: %w", err)
			}
			if err := binary.Read(r, binary.BigEndian, &errCode); err != nil {
				return fmt.Errorf("kafka error code: %w", err)
			}
			if err := binary.Read(r, binary.BigEndian, &offset); err != nil {
				return fmt.Errorf("kafka offset: %w", err)
			}
			if errCode != 0 {
				return fmt.Errorf("kafka broker rejected produce (partition=%d code=%d)", partition, errCode)
			}
		}
	}
	return nil
}

func writeKafkaString(w *bytes.Buffer, s string) {
	_ = binary.Write(w, binary.BigEndian, int16(len(s)))
	w.WriteString(s)
}

func writeKafkaBytes(w *bytes.Buffer, b []byte) {
	if b == nil {
		_ = binary.Write(w, binary.BigEndian, int32(-1))
		return
	}
	_ = binary.Write(w, binary.BigEndian, int32(len(b)))
	w.Write(b)
}

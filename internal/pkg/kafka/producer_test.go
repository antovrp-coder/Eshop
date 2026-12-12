package kafka

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func buildProduceResponse(corrID int32, topic string, errCode int16, offset int64) []byte {
	body := new(bytes.Buffer)
	_ = binary.Write(body, binary.BigEndian, corrID)
	_ = binary.Write(body, binary.BigEndian, int32(1))
	writeKafkaString(body, topic)
	_ = binary.Write(body, binary.BigEndian, int32(1))
	_ = binary.Write(body, binary.BigEndian, int32(0))
	_ = binary.Write(body, binary.BigEndian, errCode)
	_ = binary.Write(body, binary.BigEndian, offset)

	frame := new(bytes.Buffer)
	_ = binary.Write(frame, binary.BigEndian, int32(body.Len()))
	frame.Write(body.Bytes())
	return frame.Bytes()
}

func TestProducerPublishRoundTrip(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan error, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var reqLen int32
			if err := binary.Read(conn, binary.BigEndian, &reqLen); err != nil {
				_ = conn.Close()
				continue // health probe connection closed without sending data
			}
			reqBody := make([]byte, reqLen)
			if _, err := io.ReadFull(conn, reqBody); err != nil {
				_ = conn.Close()
				done <- err
				return
			}
			corrID := int32(binary.BigEndian.Uint32(reqBody[4:8]))
			_, err = conn.Write(buildProduceResponse(corrID, "eshop.order.events", 0, 42))
			_ = conn.Close()
			done <- err
			return
		}
	}()

	p := NewProducer(Config{
		Brokers:  []string{ln.Addr().String()},
		ClientID: "test-client",
		Timeout:  2 * time.Second,
	})
	defer func() { _ = p.Close() }()

	if !p.Healthy(context.Background()) {
		t.Fatal("expected Healthy to return true for listening broker")
	}

	if err := p.Publish(context.Background(), "eshop.order.events", "ord-1", []byte(`{"id":"ord-1"}`)); err != nil {
		t.Fatalf("publish failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("mock broker error: %v", err)
	}
}

func TestParseProduceResponseError(t *testing.T) {
	resp := buildProduceResponse(7, "eshop.order.events", 3, -1)
	if err := ParseProduceResponse(resp[4:]); err == nil {
		t.Fatal("expected error for non-zero broker error code")
	}
}

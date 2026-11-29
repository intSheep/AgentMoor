package nativeguest

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/intSheep/AgentMoor/internal/task"
)

const CodeDiagnosticsFormat = "code-diagnostics-tar.v1"
const CodeDiagnosticsMediaType = "application/x-tar"
const DiagnosticsFilename = "diagnostics.tar"

var diagnosticSlots = []struct {
	name string
	max  int64
}{
	{"receipt.json", task.MaxCodeReceiptBytes},
	{"check.stdout", task.MaxCodeCheckOutput},
	{"check.stderr", task.MaxCodeCheckOutput},
	{"native.stdout", task.MaxCodeNativeStdout},
	{"native.stderr", task.MaxCodeNativeStderr},
}

func (b BlobMeta) diagnostics() error {
	if err := b.validate(); err != nil {
		return err
	}
	if b.Format != CodeDiagnosticsFormat || b.MediaType != CodeDiagnosticsMediaType || b.Size > task.MaxCodeDiagnostics {
		return fmt.Errorf("invalid bounded code diagnostics metadata")
	}
	return nil
}

// ValidateDiagnostics reads only five bounded raw slots. It neither extracts
// files nor interprets a guest receipt as a proof of correct customer code.
func ValidateDiagnostics(ctx context.Context, source io.Reader) error {
	reader := &io.LimitedReader{R: contextReader{ctx, source}, N: task.MaxCodeDiagnostics + 1}
	var checkBytes int64
	for i, slot := range diagnosticSlots {
		header, err := nextHeader(reader)
		if err != nil {
			return err
		}
		if header.Name != slot.name || header.Size > slot.max || i == 0 && header.Size == 0 {
			return fmt.Errorf("invalid code diagnostics slot")
		}
		if i == 1 || i == 2 {
			checkBytes += header.Size
			if checkBytes > task.MaxCodeCheckOutput {
				return fmt.Errorf("code diagnostics check output exceeds limit")
			}
		}
		if i == 0 {
			raw := make([]byte, header.Size)
			if _, err = io.ReadFull(reader, raw); err != nil {
				return err
			}
			trimmed := bytes.TrimSpace(raw)
			if !json.Valid(raw) || len(trimmed) == 0 || trimmed[0] != '{' {
				return fmt.Errorf("code receipt must be a bounded JSON object")
			}
		} else if _, err = io.CopyN(io.Discard, reader, header.Size); err != nil {
			return err
		}
		if err = padding(reader, header.Size); err != nil {
			return err
		}
	}
	if _, err := nextHeader(reader); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("extra code diagnostics slot")
	}
	if reader.N < 1 {
		return fmt.Errorf("code diagnostics exceed total limit")
	}
	return nil
}

func diagnosticBytes(failure *task.CodeFailure, checkLimit int64) ([]byte, error) {
	if err := failure.Validate(); err != nil {
		return nil, err
	}
	if int64(len(failure.CheckStdout))+int64(len(failure.CheckStderr)) > checkLimit {
		return nil, fmt.Errorf("code check output exceeds assigned limit")
	}
	values := [][]byte{failure.Receipt, failure.CheckStdout, failure.CheckStderr, failure.NativeStdout, failure.NativeStderr}
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for i, slot := range diagnosticSlots {
		if err := writer.WriteHeader(&tar.Header{Name: slot.name, Mode: 0600, Size: int64(len(values[i])), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0)}); err != nil {
			return nil, err
		}
		if _, err := writer.Write(values[i]); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > task.MaxCodeDiagnostics {
		return nil, fmt.Errorf("code diagnostics exceed total limit")
	}
	if err := ValidateDiagnostics(context.Background(), bytes.NewReader(buffer.Bytes())); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeCodeFailure(ctx context.Context, dst io.Writer, request Request, capture string, failure *task.CodeFailure, code *task.CodeConfig, limits Limits) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := diagnosticBytes(failure, code.MaxOutputBytes)
	if err != nil {
		return err
	}
	name := filepath.Join(capture, DiagnosticsFilename)
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	closed := file.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	digest := sha256.Sum256(raw)
	meta := BlobMeta{Format: CodeDiagnosticsFormat, MediaType: CodeDiagnosticsMediaType, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(raw))}
	result := Result{Version: Protocol, AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, RuntimeVersion: request.RuntimeVersion, Error: failure.Code, Diagnostics: &meta}
	if err = result.Match(request); err != nil {
		return err
	}
	return writeSealedResult(ctx, capture, dst, result, map[string]string{DiagnosticsFilename: name}, limits)
}

func inspectFailureParts(ctx context.Context, reader io.Reader, meta BlobMeta) error {
	header, err := nextHeader(reader)
	if err != nil {
		return err
	}
	if header.Name != DiagnosticsFilename || header.Size != meta.Size {
		return fmt.Errorf("diagnostics slot differs from metadata")
	}
	raw := make([]byte, meta.Size)
	if _, err = io.ReadFull(contextReader{ctx, reader}, raw); err != nil {
		return err
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != meta.SHA256 {
		return fmt.Errorf("diagnostics checksum mismatch")
	}
	if err = ValidateDiagnostics(ctx, bytes.NewReader(raw)); err != nil {
		return err
	}
	if err = padding(reader, meta.Size); err != nil {
		return err
	}
	if _, err = nextHeader(reader); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("extra failure envelope slot")
	}
	return nil
}

// InspectResult validates a sealed envelope without creating directories or
// restoring a project/native session on the trusted control plane.
func InspectResult(ctx context.Context, source io.Reader, expected Request, limits Limits) (Result, error) {
	l, err := limits.normalized()
	if err != nil {
		return Result{}, err
	}
	if err = expected.Validate(); err != nil {
		return Result{}, err
	}
	if source == nil {
		return Result{}, fmt.Errorf("missing result source")
	}
	reader := &io.LimitedReader{R: contextReader{ctx, source}, N: l.MaxOutputBytes + 1}
	var result Result
	raw, _, err := readMetadata(reader, "result.json", min(int64(MaxResultJSONBytes), l.MaxOutputBytes), &result)
	if err != nil {
		return Result{}, err
	}
	if err = result.Match(expected); err != nil {
		return Result{}, err
	}
	if envelopeSize(len(raw), resultParts(result)) > l.MaxOutputBytes {
		return Result{}, fmt.Errorf("guest result exceeds output limit")
	}
	if result.Error != "" {
		err = inspectFailureParts(ctx, reader, *result.Diagnostics)
	} else {
		err = readParts(ctx, reader, nil, resultParts(result))
	}
	if err != nil {
		return Result{}, err
	}
	if reader.N < 1 {
		return Result{}, fmt.Errorf("guest result exceeds output limit")
	}
	return result, nil
}

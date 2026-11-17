package service

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cslemes/balancas_consinco/internal/config"
	"github.com/cslemes/balancas_consinco/internal/sftpclient"
)

func TestDeliverStoreRejectsMissingLocalDirectory(t *testing.T) {
	cfg := &config.Config{Sync: config.SyncConfig{LocalBaseDir: t.TempDir()}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var manifest []DeliveryFile
	err := DeliverStore(ctx, cfg, "BAL01", &manifest, func() error {
		t.Fatal("não deve alterar o manifesto")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "destino local") {
		t.Fatalf("esperado erro de destino local antes de conectar, recebido %v", err)
	}
}

type retryDeliveryClient struct {
	files     []sftpclient.RemoteFileInfo
	downloads int
	removals  int
	removeErr error
}

func (c *retryDeliveryClient) ListFiles(string) ([]sftpclient.RemoteFileInfo, error) {
	return c.files, nil
}

func (c *retryDeliveryClient) DownloadFile(_ string, dst io.Writer) error {
	c.downloads++
	_, err := io.WriteString(dst, "carga")
	return err
}

func (c *retryDeliveryClient) RemoveFile(string) error {
	c.removals++
	return c.removeErr
}

func TestDeliverFilesRetriesRemovalWithoutCopyingAgain(t *testing.T) {
	local := t.TempDir()
	failure := errors.New("falha temporária ao excluir")
	client := &retryDeliveryClient{
		files:     []sftpclient.RemoteFileInfo{{Name: "TXITENS.TXT", Size: 5, ModTime: time.Now()}},
		removeErr: failure,
	}
	var manifest, saved []DeliveryFile
	persist := func() error {
		saved = append([]DeliveryFile(nil), manifest...)
		return nil
	}
	ctx := context.Background()
	if err := deliverFiles(ctx, client, "BAL01", local, &manifest, persist); !errors.Is(err, failure) {
		t.Fatalf("erro de exclusão esperado, recebido %v", err)
	}
	if len(saved) != 1 || !saved[0].Copied {
		t.Fatalf("cópia não registrada antes da exclusão: %+v", saved)
	}
	// O MGV pode consumir a carga antes da próxima tentativa.
	if err := os.Remove(filepath.Join(local, "TXITENS.TXT")); err != nil {
		t.Fatal(err)
	}
	manifest = saved
	client.removeErr = nil
	if err := deliverFiles(ctx, client, "BAL01", local, &manifest, persist); err != nil {
		t.Fatal(err)
	}
	if client.downloads != 1 || client.removals != 2 {
		t.Fatalf("downloads=%d, exclusões=%d", client.downloads, client.removals)
	}
}

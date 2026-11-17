package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cslemes/balancas_consinco/internal/config"
	"github.com/cslemes/balancas_consinco/internal/mapper"
	"github.com/cslemes/balancas_consinco/internal/pathguard"
	"github.com/cslemes/balancas_consinco/internal/sftpclient"
	"github.com/cslemes/balancas_consinco/internal/syncer"
)

type DeliveryFile struct {
	sftpclient.RemoteFileInfo
	Copied bool
}

// DeliverStore resumes delivery of a single Oracle export. Persist must save
// the manifest and copy status before any corresponding remote deletion.
func DeliverStore(ctx context.Context, cfg *config.Config, folder string, manifest *[]DeliveryFile, persist func() error) error {
	folderMapper, err := mapper.NewFolderMapper(cfg.Sync.FolderPattern)
	if err != nil {
		return err
	}
	local, ok := folderMapper.GetLocalFolder(cfg.Sync.LocalBaseDir, folder)
	if !ok || !pathguard.IsSafeComponent(folder) {
		return fmt.Errorf("pasta da loja incompatível com o mapeamento: %q", folder)
	}
	info, err := os.Stat(local)
	if err != nil {
		return fmt.Errorf("destino local %q: %w", local, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("destino local %q não é um diretório", local)
	}
	client := sftpclient.NewSFTPManager(cfg)
	if err := client.ConnectContext(ctx); err != nil {
		return err
	}
	defer client.Close()
	stop := client.CloseOnContext(ctx)
	defer stop()

	remote := path.Join(cfg.Sync.RemoteBaseDir, folder)
	return deliverFiles(ctx, client, remote, local, manifest, persist)
}

type deliveryClient interface {
	ListFiles(string) ([]sftpclient.RemoteFileInfo, error)
	DownloadFile(string, io.Writer) error
	RemoveFile(string) error
}

func deliverFiles(ctx context.Context, client deliveryClient, remote, local string, manifest *[]DeliveryFile, persist func() error) error {
	files, err := client.ListFiles(remote)
	if err != nil {
		return err
	}
	current := make(map[string]sftpclient.RemoteFileInfo)
	for _, file := range files {
		if strings.EqualFold(path.Ext(file.Name), ".txt") && !strings.EqualFold(file.Name, "TXFORN.TXT") {
			current[file.Name] = file
		}
	}
	if len(*manifest) == 0 {
		var batch []DeliveryFile
		hasTrigger := false
		for _, file := range current {
			batch = append(batch, DeliveryFile{RemoteFileInfo: file})
			hasTrigger = hasTrigger || deliveryOrder(file.Name) > 0
		}
		if !hasTrigger {
			return fmt.Errorf("exportação sem arquivo de itens em %s", remote)
		}
		sort.Slice(batch, func(i, j int) bool {
			a, b := batch[i].Name, batch[j].Name
			if deliveryOrder(a) != deliveryOrder(b) {
				return deliveryOrder(a) < deliveryOrder(b)
			}
			return a < b
		})
		*manifest = batch
		if err := persist(); err != nil {
			return err
		}
	}

	for i := range *manifest {
		file := &(*manifest)[i]
		if !pathguard.IsSafeComponent(file.Name) {
			return fmt.Errorf("nome inválido no manifesto: %q", file.Name)
		}
		actual, exists := current[file.Name]
		if !exists && file.Copied {
			continue
		}
		if !exists || actual.Size != file.Size || !actual.ModTime.Equal(file.ModTime) {
			return fmt.Errorf("arquivo remoto ausente ou alterado: %s", file.Name)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		source := path.Join(remote, file.Name)
		if !file.Copied {
			destination := filepath.Join(local, file.Name)
			err := syncer.WriteDurable(destination, file.ModTime, func(dst io.Writer) error {
				counter := &countingWriter{Writer: dst}
				if err := client.DownloadFile(source, counter); err != nil {
					return err
				}
				if counter.written != file.Size {
					return fmt.Errorf("download incompleto: %s", source)
				}
				return nil
			})
			if err != nil {
				return err
			}
			file.Copied = true
			if err := persist(); err != nil {
				return err
			}
		}
		if err := client.RemoveFile(source); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func deliveryOrder(name string) int {
	switch strings.ToUpper(name) {
	case "ITENSMGV.TXT":
		return 1
	case "TXITENS.TXT":
		return 2
	default:
		return 0
	}
}

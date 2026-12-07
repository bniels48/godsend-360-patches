// session.go - one console session per saves operation.
package saves

import (
	"godsend/infrastructure/transfer"
	"godsend/infrastructure/xboxfs"
)

// console is an open session with the file-manager operations this service
// uses. Holding one for a whole operation matters: a full backup walks every
// profile and title, and opening a session per listing cost hundreds of
// connects.
type console struct{ fs xboxfs.FS }

func (s *Service) open(ip string) (*console, error) {
	fs, err := s.FTPMgr.FTP.Broker.OpenRetry(ip, xboxfs.Read)
	if err != nil {
		return nil, err
	}
	return &console{fs: fs}, nil
}

func (c *console) close() { c.fs.Close() }

func (c *console) List(path string) ([]transfer.DirEntry, error) {
	if path == "" {
		path = "/"
	}
	entries, err := c.fs.List(path)
	return transfer.DirEntries(entries), err
}

func (c *console) DownloadFile(remotePath, localPath string) error {
	return transfer.Get(c.fs, remotePath, localPath)
}

func (c *console) UploadSingleFile(localPath, remotePath string) error {
	return transfer.Put(c.fs, localPath, remotePath)
}

func (c *console) Mkdir(path string) error { return xboxfs.MkdirAll(c.fs, path) }

func (c *console) Delete(path string) error { return xboxfs.RemoveAll(c.fs, path) }

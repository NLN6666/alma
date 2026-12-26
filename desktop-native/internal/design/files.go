package design

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Only the static, single-frame subset emitted here is accepted. Never parse
// TSX, follow manifest paths, install packages or start a preview server.
const manifest = `{"version":1,"type":"vetta-design","canvas":{"x":0,"y":0,"zoom":1},"frames":[{"id":"alma","file":"frames/alma.tsx","x":0,"y":0,"width":960,"height":600,"title":"Alma","radius":0,"meta":{"width":960,"height":600,"title":"Alma"}}]}`
const frame = `import preview from "../preview.png";
export const frame = { width: 960, height: 600, title: "Alma" };
export default function Page() { return <img src={preview} width={960} height={600} alt="Alma" />; }
`

func Read(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, ErrSource
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil || len(data) > limit {
		return nil, ErrSource
	}
	return data, nil
}
func Write(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".alma-design-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func Bundle(path string, source, preview []byte) error {
	if !strings.HasSuffix(strings.ToLower(path), ".vetd") {
		path += ".vetd"
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return errors.New("请为 .vetd 选择新名称，不覆盖已有目录。")
	}
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".alma-vetd-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = os.Mkdir(filepath.Join(tmp, "frames"), 0700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"design.json": []byte(manifest), "frames/alma.tsx": []byte(frame), "preview.png": preview, "alma.json": source, "alma.sha256": []byte(digest(source) + digest(preview))} {
		if err = os.WriteFile(filepath.Join(tmp, name), data, 0600); err != nil {
			return err
		}
	}
	return os.Rename(tmp, path)
}
func OpenPath(path string) (*Document, error) {
	if filepath.Base(path) != "design.json" || !strings.HasSuffix(strings.ToLower(filepath.Dir(path)), ".vetd") {
		data, err := Read(path, MaxSource)
		if err != nil {
			return nil, err
		}
		return Open(data)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	read := func(name string, limit int) []byte {
		f, e := root.Open(filepath.FromSlash(name))
		if e != nil {
			return nil
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() || st.Size() > int64(limit) {
			return nil
		}
		b, e := io.ReadAll(io.LimitReader(f, int64(limit+1)))
		if e != nil || len(b) > limit {
			return nil
		}
		return b
	}
	if string(read("design.json", 4096)) != manifest || string(read("frames/alma.tsx", 4096)) != frame {
		return nil, ErrSource
	}
	source, preview := read("alma.json", MaxSource), read("preview.png", MaxAsset)
	if len(preview) == 0 || !bytes.Equal(read("alma.sha256", 128), []byte(digest(source)+digest(preview))) {
		return nil, ErrSource
	}
	return Open(source)
}

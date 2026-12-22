package apphost

// 旧版会话库并入用户级库：以前每个项目一个库（<项目>/.tenon/state.db + blobs/），现在一个用户一个库。
// 打开一个工作区时，项目里还有旧库就把它的会话并进来、记上这个工作区，再把旧库改名成
// state.db.imported（不删：要回退时改回原名即可）。附件目录只复制不动。
//
// 并入本身是存储实现的事：框架只编排（找旧库、判断是不是当前库、改名、出提示），
// 真正读旧库写新库由存储插件实现 LegacyImporter。没有实现这个接口的存储插件会跳过，不报错。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Sevyn17/tenon/runtime/appid"
)

// LegacyImportedSuffix 并入后旧库文件的新后缀。
const LegacyImportedSuffix = ".imported"

// LegacyImportResult 并库结果，由存储插件的 LegacyImporter 返回。
type LegacyImportResult struct {
	Sessions int      // 导入的会话数（含子会话）
	Skipped  []string // 本库已有、没导入的会话 id
}

// LegacyImporter 存储插件可选实现的旧库并入能力。
// 由登记为 service:db 的存储句柄实现（assemble.DBHandle 那个值），
// 框架在打开工作区时用类型断言调用；没实现就跳过。
// 断言打在句柄上而不是 DB() 的返回值上：并入要同时用到库和附件存储，
// 两者都挂在句柄上，返回值（store.Store）只有库。
type LegacyImporter interface {
	// Import 把旧库并进本库，未记工作区的会话记成 workspace；重试时按 id 跳过已有会话并返回 Skipped。
	Import(ctx context.Context, path, workspace string) (LegacyImportResult, error)
	// Path 当前库的文件路径，用来判断旧库是不是就是当前库。
	Path() string
}

type blobImporter interface {
	ImportDir(src string) (int, error)
}

// importLegacy 并入 root/.tenon 下的旧库；没有旧库、存储插件不支持并入、
// 或者旧库就是当前库时什么也不做。返回给用户看的提示；出错也只提示，不挡启动。
func (r *Runtime) importLegacy(ctx context.Context) []string {
	if r.Rt == nil || r.Rt.Store == nil {
		return nil
	}
	dir := appid.Project(r.Root)
	old := filepath.Join(dir, "state.db")
	st, err := os.Stat(old)
	if err != nil || st.IsDir() {
		return nil
	}
	db, ok := r.Rt.Store.(LegacyImporter)
	if !ok {
		return nil // 存储插件不支持并入旧库，不动
	}
	if cur, err := os.Stat(db.Path()); err == nil && os.SameFile(cur, st) {
		return nil
	}
	res, err := db.Import(ctx, old, WorkspaceKey(r.Root))
	if err != nil {
		return []string{fmt.Sprintf("旧会话库 %s 没能并入用户级会话库：%v（原样保留，下次启动再试）", old, err)}
	}
	msg := fmt.Sprintf("已把这个项目的 %d 个旧会话并入用户级会话库", res.Sessions)
	if len(res.Skipped) > 0 {
		msg += fmt.Sprintf("；%d 个会话 id 已存在，没有导入", len(res.Skipped))
	}
	blobs, _ := r.Rt.Store.Blobs().(blobImporter)
	if err := importLegacyBlobs(filepath.Join(dir, "blobs"), blobs); err != nil {
		return []string{msg, fmt.Sprintf("旧附件目录没能全部复制：%v（保留旧库，下次启动再试）", err)}
	}
	if err := renameLegacy(old, os.Rename); err != nil {
		return []string{msg, fmt.Sprintf("旧会话库改名失败：%v（请核对原文件和备份）", err)}
	}
	return []string{msg + "（旧库改名为 " + filepath.Base(old) + LegacyImportedSuffix + "）"}
}

func importLegacyBlobs(dir string, blobs blobImporter) error {
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s 不是目录", dir)
	}
	if blobs != nil {
		_, err := blobs.ImportDir(dir)
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	if _, err := directory.Readdirnames(1); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("当前存储不支持导入旧附件")
	}
	return nil
}

func renameLegacy(old string, rename func(string, string) error) error {
	checkTarget := func(target string) error {
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("目标文件 %s 已存在", target)
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var files []string
	for _, file := range []string{old, old + "-wal", old + "-shm"} {
		if _, err := os.Lstat(file); err != nil {
			if file != old && os.IsNotExist(err) {
				continue
			}
			return err
		}
		if err := checkTarget(file + LegacyImportedSuffix); err != nil {
			return err
		}
		files = append(files, file)
	}
	move := func(from, to string) error {
		if err := checkTarget(to); err != nil {
			return err
		}
		return rename(from, to)
	}
	for index, file := range files {
		if err := move(file, file+LegacyImportedSuffix); err != nil {
			for previous := index - 1; previous >= 0; previous-- {
				original := files[previous]
				if restoreErr := move(original+LegacyImportedSuffix, original); restoreErr != nil {
					err = errors.Join(err, fmt.Errorf("回滚 %s 失败，需人工核对：%w", original, restoreErr))
				}
			}
			return err
		}
	}
	return nil
}

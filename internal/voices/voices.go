// Package voices 管理「克隆音色」参考音频库。
//
// 零样本克隆（XTTS / Breeze / ChatTTS / Qwen3-TTS Base）都只要一段几秒的
// 参考音频，所以这里就做一个很薄的目录管理：
//
//	<root>/voices/            用户上传 / 导入的参考音频都放这儿
//
// 存进来之后 UI 侧只需要拿到文件名（`id`），合成时把 `ref_audio` 传回去，
// 由 `core.Synthesize` 换成绝对路径交给 worker —— 前端永远不用知道真实路径，
// 也就没有路径穿越的问题。
package voices

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrNotFound 表示这条参考音频（或这个文件）不存在，API 层映射成 404。
var ErrNotFound = errors.New("参考音频不存在")

// ErrBadInput 表示用户给的东西不合法（格式、体积、路径），API 层映射成 400。
var ErrBadInput = errors.New("参考音频不合法")

// MaxBytes 是单个参考音频的体积上限：克隆只要几秒，给 32 MiB 已经很宽松了。
const MaxBytes = 32 << 20

// allowedExts 是库里允许存在的参考音频格式。
//
// 正常的入库路径都会先转成 wav（见 core.importVoiceFile），这里多留几种
// 是为了兼容老版本直接丢进 voices/ 目录的文件：wav / flac 所有引擎都能读
// （soundfile / wave），mp3 / ogg / m4a 靠 torchaudio(torchcodec) 或
// libsndfile ≥1.1，读不了时引擎会报错说明。
var allowedExts = map[string]bool{
	".wav":  true,
	".flac": true,
	".mp3":  true,
	".ogg":  true,
	".m4a":  true,
}

// convertibleExts 是「能转成 wav」的输入格式。
//
// 比 allowedExts 宽：选择器里挑出来的可能是手机录音（m4a / amr）、
// 网页扒下来的（webm / mp4）或者 Windows 的 wma。真能不能解出来
// 交给 python 那边的解码器排队（soundfile → wave → ffmpeg），
// 这里只用来在明显不认识的后缀上早点报错。
var convertibleExts = map[string]bool{
	".wav":  true,
	".wave": true,
	".flac": true,
	".mp3":  true,
	".ogg":  true,
	".oga":  true,
	".opus": true,
	".m4a":  true,
	".mp4":  true,
	".aac":  true,
	".wma":  true,
	".aiff": true,
	".aif":  true,
	".amr":  true,
	".webm": true,
	".mkv":  true,
	".caf":  true,
	".3gp":  true,
}

// IsWAV 说这个文件名是不是 wav（已经是 wav 就不用再转一遍）。
func IsWAV(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".wav" || ext == ".wave"
}

// Convertible 说这个文件名能不能先转成 wav 再入库。
func Convertible(name string) bool {
	return convertibleExts[strings.ToLower(filepath.Ext(name))]
}

// CleanPath 收拾用户给的路径：从资源管理器「复制文件地址」粘过来会带引号，
// 前后还可能有空白。
func CleanPath(path string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(path), `"`))
}

// Voice 是一条参考音频。
type Voice struct {
	// ID 是文件名（不含目录），也是前端拿到的标识。
	ID string `json:"id"`
	// Name 是展示名：原文件名去掉扩展名。
	Name string `json:"name"`
	// Path 是绝对路径（只给界面展示用，合成时用 ID 就行）。
	Path string `json:"path"`
	// Size 是字节数。
	Size int64 `json:"size"`
	// DurationMS 是时长（只有 wav 能直接算出来，其它格式为 0）。
	DurationMS uint64 `json:"duration_ms,omitempty"`
	// CreatedAt 是文件修改时间（用来倒序排）。
	CreatedAt time.Time `json:"created_at"`
}

// indexFile 存「文件名 → 展示名」的对照表。
//
// 文件名是内容寻址的 `clone-<sha1 前 12 位>.wav`，光看文件名永远只能显示
// 「克隆音色 abc123」——用户导入时那句「我的录音」会丢，列表一刷新看起来
// 就像「选中的取样被换成了另一条」。所以展示名单独记一份。
const indexFile = "index.json"

// Store 是一个参考音频目录。
type Store struct{ Dir string }

// New 建一个 store（目录不会立刻创建）。
func New(dir string) *Store { return &Store{Dir: dir} }

// List 列出目录里的参考音频，最近的排前面。
func (s *Store) List() ([]Voice, error) {
	out := []Voice{}
	if s == nil || s.Dir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("读取参考音频目录失败: %w", err)
	}
	index := s.readIndex()
	for _, entry := range entries {
		if entry.IsDir() || !allowedExts[strings.ToLower(filepath.Ext(entry.Name()))] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(s.Dir, entry.Name())
		name := displayName(entry.Name())
		if saved, ok := index[entry.Name()]; ok && saved != "" {
			name = saved
		}
		out = append(out, Voice{
			ID:         entry.Name(),
			Name:       name,
			Path:       path,
			Size:       info.Size(),
			DurationMS: wavDurationMS(path),
			CreatedAt:  info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// Save 把 reader 里的内容存成一条参考音频。name 只用来取扩展名和展示名。
func (s *Store) Save(name string, r io.Reader) (Voice, error) {
	if s == nil || s.Dir == "" {
		return Voice{}, errors.New("没有配置参考音频目录")
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !allowedExts[ext] {
		return Voice{}, fmt.Errorf("%w：不支持的格式 %q，请用 wav / flac / mp3 / ogg / m4a", ErrBadInput, ext)
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return Voice{}, fmt.Errorf("创建参考音频目录失败: %w", err)
	}

	// 先落临时文件：算 sha1 拿稳定的文件名，顺便卡住体积上限。
	tmp, err := os.CreateTemp(s.Dir, ".upload-*"+ext)
	if err != nil {
		return Voice{}, fmt.Errorf("写入失败: %w", err)
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name()) // 成功时已经 rename 掉了，这里删不到东西
	}()

	hash := sha1.New()
	written, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return Voice{}, fmt.Errorf("读取上传内容失败: %w", err)
	}
	if written == 0 {
		return Voice{}, fmt.Errorf("%w：上传的文件是空的", ErrBadInput)
	}
	if written > MaxBytes {
		return Voice{}, fmt.Errorf("%w：体积超限（上限 %d MiB）", ErrBadInput, MaxBytes>>20)
	}
	if err := tmp.Close(); err != nil {
		return Voice{}, fmt.Errorf("写入失败: %w", err)
	}

	final := fmt.Sprintf("clone-%s%s", hex.EncodeToString(hash.Sum(nil))[:12], ext)
	path := filepath.Join(s.Dir, final)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return Voice{}, fmt.Errorf("保存参考音频失败: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return Voice{}, err
	}
	s.rememberName(final, displayName(name))
	return Voice{
		ID:         final,
		Name:       displayName(name),
		Path:       path,
		Size:       info.Size(),
		DurationMS: wavDurationMS(path),
		CreatedAt:  info.ModTime(),
	}, nil
}

// Import 把本机上的一个音频文件复制进库（桌面壳没有文件选择器时，
// 用户直接粘路径）。
func (s *Store) Import(path string) (Voice, error) {
	path = CleanPath(path)
	if path == "" {
		return Voice{}, fmt.Errorf("%w：请给出参考音频的完整路径", ErrBadInput)
	}
	info, err := os.Stat(path)
	if err != nil {
		// 导入时路径是「用户输入」，所以算 400 而不是 404
		return Voice{}, fmt.Errorf("%w：找不到这个文件 %s", ErrBadInput, path)
	}
	if info.IsDir() {
		return Voice{}, fmt.Errorf("%w：这是个目录，不是音频文件 %s", ErrBadInput, path)
	}
	if info.Size() > MaxBytes {
		return Voice{}, fmt.Errorf("%w：体积超限（上限 %d MiB）", ErrBadInput, MaxBytes>>20)
	}
	file, err := os.Open(path)
	if err != nil {
		return Voice{}, fmt.Errorf("读取失败: %w", err)
	}
	defer file.Close()
	voice, err := s.Save(filepath.Base(path), file)
	if err != nil {
		return Voice{}, err
	}
	voice.Name = displayName(filepath.Base(path))
	s.rememberName(voice.ID, voice.Name)
	// 列表按入库时间倒序：不要用原文件的 mtime，否则「刚导入一段去年录的音频」
	// 会掉到列表最后，界面看起来就像选中的取样被换成了别的
	return voice, nil
}

// ImportConverted 把「已经转好的 wav」存进库，展示名沿用原文件名（ref.mp3
// 转出来的 wav，列表里还叫 ref，不是 clone-<hash>）。
func (s *Store) ImportConverted(original, wavPath string) (Voice, error) {
	file, err := os.Open(wavPath)
	if err != nil {
		return Voice{}, fmt.Errorf("读取转好的 wav 失败: %w", err)
	}
	defer file.Close()

	// 让 Save 按 .wav 判断扩展名，展示名再改回原始文件名（去扩展名）
	stem := strings.TrimSuffix(filepath.Base(CleanPath(original)), filepath.Ext(original))
	voice, err := s.Save(stem+".wav", file)
	if err != nil {
		return Voice{}, err
	}
	// 展示名沿用原文件名（ref.mp3 转出来的 wav 在列表里还叫 ref）
	voice.Name = displayName(filepath.Base(CleanPath(original)))
	s.rememberName(voice.ID, voice.Name)
	return voice, nil
}

// Resolve 把 id 换成绝对路径，同时挡掉目录穿越。
func (s *Store) Resolve(id string) (string, error) {
	if s == nil || s.Dir == "" {
		return "", errors.New("没有配置参考音频目录")
	}
	name := filepath.Base(strings.TrimSpace(id))
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "", fmt.Errorf("%w：id 不合法", ErrBadInput)
	}
	if !allowedExts[strings.ToLower(filepath.Ext(name))] {
		return "", fmt.Errorf("%w：%q 的格式不支持", ErrBadInput, name)
	}
	path := filepath.Join(s.Dir, name)
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("%w（可能已被删除）：%s", ErrNotFound, name)
	}
	return path, nil
}

// Delete 删掉一条参考音频。
func (s *Store) Delete(id string) error {
	path, err := s.Resolve(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("删除失败: %w", err)
	}
	s.forgetName(filepath.Base(path))
	return nil
}

// ---------------------------------------------------------------- 展示名索引

// readIndex 读对照表；文件不存在 / 坏了都当成空表（展示名丢了不算致命）。
func (s *Store) readIndex() map[string]string {
	out := map[string]string{}
	if s == nil || s.Dir == "" {
		return out
	}
	data, err := os.ReadFile(filepath.Join(s.Dir, indexFile))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]string{}
	}
	return out
}

// writeIndex 落盘：先写临时文件再 rename，半个 index.json 比丢了名字更糟。
func (s *Store) writeIndex(idx map[string]string) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".index-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.Dir, indexFile))
}

// rememberName 记住一条取样的展示名。名字只影响界面，写不进去不该让导入失败。
func (s *Store) rememberName(id, name string) {
	if s == nil || s.Dir == "" || id == "" || name == "" {
		return
	}
	// 「克隆音色 xxxx」是兜底名，不值得记（记了反而把后来导入的真名字盖掉）
	if strings.HasPrefix(name, "克隆音色 ") {
		return
	}
	idx := s.readIndex()
	if idx[id] == name {
		return
	}
	idx[id] = name
	_ = s.writeIndex(idx)
}

// forgetName 在删除取样时把对照表里的那条也去掉。
func (s *Store) forgetName(id string) {
	if s == nil || s.Dir == "" || id == "" {
		return
	}
	idx := s.readIndex()
	if _, ok := idx[id]; !ok {
		return
	}
	delete(idx, id)
	_ = s.writeIndex(idx)
}

// DisplayNameFor 按文件名算展示名（去掉扩展名和 clone- 前缀）。
func DisplayNameFor(name string) string { return displayName(name) }

// displayName 去掉扩展名和 `clone-<hash>` 前缀，剩下的当作展示名。
func displayName(name string) string {
	base := filepath.Base(name)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if strings.HasPrefix(stem, "clone-") {
		return "克隆音色 " + strings.TrimPrefix(stem, "clone-")
	}
	return stem
}

// wavDurationMS 从 RIFF 头里算时长；不是 wav / 解析不了就返回 0。
func wavDurationMS(path string) uint64 {
	if !strings.EqualFold(filepath.Ext(path), ".wav") {
		return 0
	}
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()

	var header [12]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return 0
	}
	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		return 0
	}
	var byteRate uint32
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(file, chunk[:]); err != nil {
			return 0
		}
		size := uint32(chunk[4]) | uint32(chunk[5])<<8 | uint32(chunk[6])<<16 | uint32(chunk[7])<<24
		// RIFF 的 chunk 按偶数字节对齐，奇数长度后面有一个填充字节
		padded := int64(size)
		if size%2 == 1 {
			padded++
		}
		switch string(chunk[0:4]) {
		case "fmt ":
			body := make([]byte, size)
			if _, err := io.ReadFull(file, body); err != nil {
				return 0
			}
			if len(body) >= 12 {
				byteRate = uint32(body[8]) | uint32(body[9])<<8 | uint32(body[10])<<16 | uint32(body[11])<<24
			}
			// MCI 存出来的 wav 头里 byteRate 是错的（实测 24kHz/16bit/单声道写成了
			// 11025），照着它算时长能差 4 倍。PCM 就自己按 采样率×声道×位深 重算。
			if len(body) >= 16 {
				format := uint16(body[0]) | uint16(body[1])<<8
				channels := uint32(body[2]) | uint32(body[3])<<8
				rate := uint32(body[4]) | uint32(body[5])<<8 | uint32(body[6])<<16 | uint32(body[7])<<24
				bits := uint32(body[14]) | uint32(body[15])<<8
				if format == 1 && channels > 0 && rate > 0 && bits > 0 {
					byteRate = rate * channels * bits / 8
				}
			}
			if padded > int64(size) {
				if _, err := file.Seek(1, io.SeekCurrent); err != nil {
					return 0
				}
			}
		case "data":
			if byteRate == 0 {
				return 0
			}
			return uint64(float64(size) / float64(byteRate) * 1000)
		default:
			if _, err := file.Seek(padded, io.SeekCurrent); err != nil {
				return 0
			}
		}
	}
}

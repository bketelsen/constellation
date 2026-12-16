package updater

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	repository = "bketelsen/constellation"
	workflow   = ".github/workflows/release.yml"

	maxArchive = 1 << 30
	maxSmall   = 16 << 20
)

// Release is a release at GitHub.
type Release struct {
	Version   string // the tag, such as v0.3.1
	Published time.Time
}

var versionForm = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

// IsVersion says whether the text is the version of a release.
func IsVersion(text string) bool { return versionForm.MatchString(text) }

func newer(a, b string) bool {
	one, two := versionForm.FindStringSubmatch(a), versionForm.FindStringSubmatch(b)
	for i := 1; i < len(one) && i < len(two); i++ {
		x, _ := strconv.Atoi(one[i])
		y, _ := strconv.Atoi(two[i])
		if x != y {
			return x > y
		}
	}
	return false
}

// GitHub has the releases of this repository.
type GitHub struct {
	HTTP *http.Client
	Arch string
	// Attested fails unless the release workflow of this repository built the file for the
	// version. bundle is the file with the attestation.
	Attested func(ctx context.Context, file, bundle, version string) error
}

// Latest returns the newest release that is neither a draft nor a prerelease.
func (g GitHub) Latest(ctx context.Context) (Release, error) {
	var answer bytes.Buffer
	if err := g.get(ctx, "https://api.github.com/repos/"+repository+"/releases/latest", &answer, maxSmall); err != nil {
		return Release{}, err
	}
	var r struct {
		Tag       string    `json:"tag_name"`
		Published time.Time `json:"published_at"`
	}
	if err := json.Unmarshal(answer.Bytes(), &r); err != nil {
		return Release{}, err
	}
	if !IsVersion(r.Tag) || r.Published.IsZero() {
		return Release{}, fmt.Errorf("the newest release has the tag %q, which is no version", r.Tag)
	}
	return Release{r.Tag, r.Published}, nil
}

// Fetch downloads the release for this machine, checks its sum and its attestation, and only
// then unpacks it into the new folder dir.
func (g GitHub) Fetch(ctx context.Context, r Release, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("constellation_%s_linux_%s", r.Version, g.Arch)
	archive, bundle := filepath.Join(dir, "archive.tar.gz"), filepath.Join(dir, "attestation.json")
	from := "https://github.com/" + repository + "/releases/download/" + r.Version + "/"

	var sums bytes.Buffer
	if err := g.get(ctx, from+"SHA256SUMS", &sums, maxSmall); err != nil {
		return err
	}
	sum := sha256.New()
	if err := g.file(ctx, from+name+".tar.gz", archive, sum, maxArchive); err != nil {
		return err
	}
	if !hasSum(sums.String(), hex.EncodeToString(sum.Sum(nil)), name+".tar.gz") {
		return errors.New("the archive does not have the sum in SHA256SUMS")
	}
	if err := g.file(ctx, from+"constellation_"+r.Version+".attestation.json", bundle, io.Discard, maxSmall); err != nil {
		return err
	}
	if err := g.Attested(ctx, archive, bundle, r.Version); err != nil {
		return err
	}
	if err := unpack(archive, dir, name); err != nil {
		return err
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "VERSION")); err != nil {
		return err
	} else if got := strings.TrimSpace(string(raw)); got != r.Version {
		return fmt.Errorf("the archive has version %q", got)
	}
	return os.Remove(archive)
}

// hasSum looks for a line as sha256sum writes it.
func hasSum(sums, sum, name string) bool {
	for lines := bufio.NewScanner(strings.NewReader(sums)); lines.Scan(); {
		if words := strings.Fields(lines.Text()); len(words) == 2 && strings.TrimPrefix(words[1], "*") == name {
			return words[0] == sum
		}
	}
	return false
}

func (g GitHub) file(ctx context.Context, url, path string, also io.Writer, most int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(g.get(ctx, url, io.MultiWriter(f, also), most), f.Close())
}

func (g GitHub) get(ctx context.Context, url string, to io.Writer, most int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // only read
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answers %s", url, resp.Status)
	}
	n, err := io.Copy(to, io.LimitReader(resp.Body, most+1))
	if err == nil && n > most {
		err = fmt.Errorf("%s is too large", url)
	}
	return err
}

// unpack writes the files below the folder top of the archive to dir. It takes only files and folders.
func unpack(archive, dir, top string) (err error) {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // only read
	packed, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // each file is closed by itself
	left := int64(2 * maxArchive)
	for files := tar.NewReader(packed); ; {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		name, ok := strings.CutPrefix(h.Name, top+"/")
		switch {
		case !ok:
			return fmt.Errorf("the archive has %q outside its folder", h.Name)
		case name == "":
		case h.Typeflag == tar.TypeDir:
			if err := root.MkdirAll(strings.TrimSuffix(name, "/"), 0o700); err != nil {
				return err
			}
		case h.Typeflag == tar.TypeReg:
			if left -= h.Size; left < 0 {
				return errors.New("the archive is too large")
			}
			out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, files)
			if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the archive has %q, which is neither a file nor a folder", h.Name)
		}
	}
}

// AttestedBy returns a check that asks the program gh, with scratch as its folder. gh needs no
// sign-in for it. Only its exit status 0 is a yes.
func AttestedBy(gh, scratch string) func(ctx context.Context, file, bundle, version string) error {
	return func(ctx context.Context, file, bundle, version string) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, gh, attestedArgs(file, bundle, version)...)
		// Nothing of the environment, which has the token for the Hub, and could have settings for gh.
		cmd.Env = []string{"HOME=" + scratch, "GH_CONFIG_DIR=" + scratch, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("gh does not confirm that this repository's workflow built the archive: %w: %s", err, bytes.TrimSpace(out))
		}
		return nil
	}
}

// attestedArgs names the one workflow, at the one tag, that may have built the file.
func attestedArgs(file, bundle, version string) []string {
	ref := "refs/tags/" + version
	return []string{"attestation", "verify", file, "--bundle", bundle, "--repo", repository,
		"--cert-identity", "https://github.com/" + repository + "/" + workflow + "@" + ref,
		"--source-ref", ref, "--deny-self-hosted-runners"}
}

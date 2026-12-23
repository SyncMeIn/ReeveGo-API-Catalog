// Command catalog-build fetches allowlisted cloud API metadata, builds cloud_api_docs.db,
// compresses it with gzip, and emits manifest.json + SHA256SUMS.
package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/syncmein/reevego-api-catalog/internal/adapter/aliyun"
	"github.com/syncmein/reevego-api-catalog/internal/fetch"
	"github.com/syncmein/reevego-api-catalog/internal/index"
	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

type configFile struct {
	Sources []schema.SourceConfig `json:"sources"`
}

func main() {
	cfgPath := flag.String("config", "manifests/sources.json", "path to sources manifest JSON")
	outDir := flag.String("out", "dist", "output directory for cloud_api_docs.db, gzip, manifest, and SHA256SUMS")
	flag.Parse()

	rawCfg, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("read config: %v", err)
	}
	var cfg configFile
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		log.Fatalf("parse config: %v", err)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatalf("mkdir out: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	fc := fetch.New(45*time.Second, fetch.DefaultMaxBytes)

	var bundles []schema.ParsedBundle
	for _, src := range cfg.Sources {
		if !src.Enabled {
			log.Printf("skip disabled source %s (%s)", src.SourceID, src.Provider)
			continue
		}
		switch src.Format {
		case "aliyun-meta-v1":
			log.Printf("fetching %s (%s)...", src.SourceID, src.BaseURL)
			b, err := aliyun.FetchAndParse(ctx, fc, src)
			if err != nil {
				log.Fatalf("source %s failed: %v", src.SourceID, err)
			}
			log.Printf("parsed %s: %d products, %d operations", src.SourceID, len(b.Products), len(b.Operations))
			bundles = append(bundles, b)
		default:
			log.Printf("source %s format %q is reserved for fixture/repo-sync mode; skipping HTTP fetch", src.SourceID, src.Format)
		}
	}

	snapshotID := "api-catalog-" + time.Now().UTC().Format("20060102-150405")
	dbPath := filepath.Join(*outDir, "cloud_api_docs.db")
	manifest, err := index.Build(ctx, dbPath, snapshotID, bundles)
	if err != nil {
		log.Fatalf("build index: %v", err)
	}

	gzPath := dbPath + ".gz"
	gzSize, gzHash, err := writeGzip(dbPath, gzPath)
	if err != nil {
		log.Fatalf("gzip db: %v", err)
	}
	manifest.GzipFile = filepath.Base(gzPath)
	manifest.GzipSizeBytes = gzSize
	manifest.GzipSHA256 = gzHash

	manifestPath := filepath.Join(*outDir, "manifest.json")
	mBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		log.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(manifestPath, append(mBytes, '\n'), 0o644); err != nil {
		log.Fatalf("write manifest: %v", err)
	}
	sums := fmt.Sprintf("%s  %s\n%s  %s\n%s  %s\n",
		manifest.DBSHA256, manifest.DBFile,
		manifest.GzipSHA256, manifest.GzipFile,
		schema.SHA256Hex(append(mBytes, '\n')), filepath.Base(manifestPath),
	)
	if err := os.WriteFile(filepath.Join(*outDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		log.Fatalf("write SHA256SUMS: %v", err)
	}
	log.Printf("built %s: %d products, %d operations, db=%d bytes, gz=%d bytes",
		snapshotID, manifest.ProductCount, manifest.OperationCount, manifest.DBSizeBytes, manifest.GzipSizeBytes)
}

func writeGzip(srcPath, dstPath string) (int64, string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	out, err := os.Create(dstPath)
	if err != nil {
		return 0, "", err
	}
	gw, err := gzip.NewWriterLevel(out, gzip.BestCompression)
	if err != nil {
		_ = out.Close()
		return 0, "", err
	}
	if _, err := io.Copy(gw, in); err != nil {
		_ = gw.Close()
		_ = out.Close()
		return 0, "", err
	}
	if err := gw.Close(); err != nil {
		_ = out.Close()
		return 0, "", err
	}
	if err := out.Close(); err != nil {
		return 0, "", err
	}
	raw, err := os.ReadFile(dstPath)
	if err != nil {
		return 0, "", err
	}
	return int64(len(raw)), schema.SHA256Hex(raw), nil
}

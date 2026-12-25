package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/storage"

	"github.com/minio/minio-go/v7"
	"github.com/spf13/cobra"
)

var (
	minioPrefix    string
	minioStats     bool
	minioRecursive bool
	minioDelete    bool
)

var minioCmd = &cobra.Command{
	Use:   "minio",
	Short: "MinIO存储桶管理",
	Long:  `查看和管理MinIO存储桶中的文件，支持列出文件、查看统计信息、递归显示目录结构、删除目录等功能。`,
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Println("开始连接MinIO服务器...")

		// 加载配置
		cfg := config.Load()
		fmt.Printf("MinIO配置: %s, Bucket: %s\n", cfg.MinioEndpoint, cfg.MinioBucket)

		// 初始化MinIO客户端
		if err := storage.InitMinio(cfg); err != nil {
			return fmt.Errorf("无法连接到MinIO: %w", err)
		}
		fmt.Println("MinIO连接成功！")

		// 创建MinIO客户端
		client, err := storage.NewMinioClient(
			cfg.MinioEndpoint,
			cfg.MinioAccessKey,
			cfg.MinioSecretKey,
			cfg.MinioBucket,
			cfg.MinioUseSSL,
		)
		if err != nil {
			return fmt.Errorf("创建MinIO客户端失败: %w", err)
		}

		if minioDelete {
			if minioPrefix == "" {
				return errors.New("删除操作需要指定目录前缀")
			}
			fmt.Printf("\n删除目录: %s\n", minioPrefix)
			deleted, err := client.DeleteDirectory(minioPrefix)
			if err != nil {
				return fmt.Errorf("删除目录失败: %w", err)
			}
			fmt.Printf("成功删除目录 %s 及其下的 %d 个文件\n", minioPrefix, deleted)
			return nil
		}

		objects, err := client.Objects(minioPrefix)
		if err != nil {
			return fmt.Errorf("列出文件失败: %w", err)
		}
		objects = files(objects)
		// 概况总是打印；-s 加上按扩展名的统计，-r 加上目录树，两者都没给时逐个列出文件
		out := cmd.OutOrStdout()
		writeSummary(out, cfg.MinioBucket, minioPrefix, objects)
		if minioStats {
			writeTypeStats(out, objects)
		}
		if minioRecursive {
			writeTree(out, objects)
		}
		if !minioStats && !minioRecursive {
			writeList(out, objects)
		}

		fmt.Println("\nMinIO操作完成！")
		return nil
	},
}

// files 去掉目录占位对象（键以 / 结尾，控制台建空目录时留下）：它们不是文件，
// 原来被算进对象数量、按“（无扩展名）”统计，逐个列出时还占一行
func files(objects []minio.ObjectInfo) []minio.ObjectInfo {
	return slices.DeleteFunc(objects, func(object minio.ObjectInfo) bool { return strings.HasSuffix(object.Key, "/") })
}

func megabytes(size int64) string {
	return fmt.Sprintf("%.2f MB", float64(size)/1024/1024)
}

func writeSummary(w io.Writer, bucket, prefix string, objects []minio.ObjectInfo) {
	var total int64
	var lastModified time.Time
	for _, object := range objects {
		total += object.Size
		if object.LastModified.After(lastModified) {
			lastModified = object.LastModified
		}
	}
	fmt.Fprintf(w, "\n存储桶: %s，前缀: %q\n", bucket, prefix)
	fmt.Fprintf(w, "对象数量: %d，总大小: %s\n", len(objects), megabytes(total))
	if len(objects) > 0 {
		fmt.Fprintf(w, "最后修改时间: %s\n", lastModified.Format(time.RFC3339))
	}
}

func writeList(w io.Writer, objects []minio.ObjectInfo) {
	fmt.Fprintln(w, "\n文件列表:")
	for _, object := range objects {
		fmt.Fprintf(w, "%s  %s  %s\n", object.Key, megabytes(object.Size), object.LastModified.Format(time.RFC3339))
	}
}

// writeTypeStats 按扩展名（取键的最后一段）统计个数，多的在前
func writeTypeStats(w io.Writer, objects []minio.ObjectInfo) {
	counts := map[string]int{}
	for _, object := range objects {
		ext := path.Ext(object.Key)
		if ext == "" {
			ext = "（无扩展名）"
		}
		counts[ext]++
	}
	exts := make([]string, 0, len(counts))
	for ext := range counts {
		exts = append(exts, ext)
	}
	slices.SortFunc(exts, func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	})

	fmt.Fprintln(w, "\n文件类型统计:")
	for _, ext := range exts {
		fmt.Fprintf(w, "%s: %d 个文件\n", ext, counts[ext])
	}
}

// writeTree 按目录缩进打印每个对象。键按字典序排好后，同一目录下的对象连成一段：
// 与上一个对象的目录逐级比较，只打印新进入的那几级目录
func writeTree(w io.Writer, objects []minio.ObjectInfo) {
	sorted := slices.Clone(objects)
	slices.SortFunc(sorted, func(a, b minio.ObjectInfo) int { return strings.Compare(a.Key, b.Key) })

	fmt.Fprintln(w, "\n目录结构:")
	var prev []string
	for _, object := range sorted {
		parts := strings.Split(object.Key, "/")
		dirs, name := parts[:len(parts)-1], parts[len(parts)-1]
		same := 0
		for same < len(dirs) && same < len(prev) && dirs[same] == prev[same] {
			same++
		}
		for level := same; level < len(dirs); level++ {
			fmt.Fprintf(w, "%s📁 %s/\n", strings.Repeat("  ", level), dirs[level])
		}
		fmt.Fprintf(w, "%s📄 %s (%s)\n", strings.Repeat("  ", len(dirs)), name, megabytes(object.Size))
		prev = dirs
	}
}

func init() {
	rootCmd.AddCommand(minioCmd)

	// 添加命令行参数
	minioCmd.Flags().StringVarP(&minioPrefix, "prefix", "p", "", "按前缀过滤文件或指定要操作的目录")
	minioCmd.Flags().BoolVarP(&minioStats, "stats", "s", false, "显示存储桶统计信息")
	minioCmd.Flags().BoolVarP(&minioRecursive, "recursive", "r", false, "递归显示目录结构")
	minioCmd.Flags().BoolVarP(&minioDelete, "delete", "d", false, "删除指定目录及其下的所有文件")

	// 添加使用说明
	minioCmd.Example = `  # 列出所有文件
  1qfm_server minio

  # 按前缀过滤文件
  1qfm_server minio -p "music/"

  # 显示存储桶统计信息
  1qfm_server minio -s

  # 递归显示目录结构
  1qfm_server minio -r -p "music/"

  # 删除目录及其下的所有文件
  1qfm_server minio -d -p "music/"

  # 同时使用多个选项
  1qfm_server minio -p "music/" -s -r`
}

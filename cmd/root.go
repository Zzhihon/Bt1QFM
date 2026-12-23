package cmd

import (
	"fmt"
	"os"

	"Bt1QFM/server"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "1qfm_server",
	Short: "1QFM is a personal FM radio service.",
	// 子命令的运行期错误由 Execute 统一打印一次：不附带用法说明，也不让 cobra 再打印一遍
	SilenceUsage:  true,
	SilenceErrors: true,
	Run: func(cmd *cobra.Command, args []string) {
		server.Start()
	},
}

// Execute executes the root command.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

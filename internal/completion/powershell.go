package completion

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

const cobraEmptyResult = `            # Just print an empty string here so the
            # shell does not start to complete paths.
            # We cannot use CompletionResult here because
            # it does not accept an empty string as argument.
            ""
`

const unchangedWordResult = `            # PowerShell rejects an empty string but offers files if we return nothing.
            $Current = $CommandAst.CommandElements |
                ForEach-Object { if ($_.Elements) { $_.Elements } else { $_ } } |
                Where-Object {
                    $_.Extent.StartOffset -lt $CursorPosition -and
                    $_.Extent.EndOffset -ge $CursorPosition
                }
            if ($Current) { $Current.Extent.Text } else { " " }
`

func WritePowerShell(writer io.Writer, root *cobra.Command, descriptions bool) error {
	generate := root.GenPowerShellCompletion
	if descriptions {
		generate = root.GenPowerShellCompletionWithDesc
	}
	var script bytes.Buffer
	if err := generate(&script); err != nil {
		return err
	}
	before, after, found := strings.Cut(script.String(), cobraEmptyResult)
	if !found {
		return errors.New("the PowerShell script from Cobra has changed: its empty result was not found")
	}
	_, err := io.WriteString(writer, before+unchangedWordResult+after)
	return err
}

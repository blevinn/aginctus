package cli

import (
	"errors"
	"io"
	"os"
	"time"

	clioutput "github.com/blevinn/aginctus/internal/cli/output"
	"github.com/blevinn/aginctus/internal/nativelifecycle"
	"github.com/spf13/cobra"
	"github.com/blevinn/aginctus/pkg/api"
)

type nativeHerdrConnectionDocument struct {
	api.TypeMeta
	OperationID string `json:"operationId"`
	Connected bool `json:"connected"`
	Detached bool `json:"detached,omitempty"`
}

func registerNativeHerdrConnection(state *cobra.Command, out io.Writer, format func()(clioutput.Format,error),project,id *string) {
	var workload, revision, wg, hg, wt, ht, vt string
	var bootstrap, detach bool
	cmd:=&cobra.Command{Use:"connect-herdr",Short:"Authorize and register one accepted workload with Herdr",Hidden:true,Args:cobra.NoArgs,
		RunE:func(cmd *cobra.Command,_ []string)error{
			f,err:=format();if err!=nil{return err}
			if f!=clioutput.JSON{return errors.New("connect-herdr requires json output")}
			var timestamps [3]time.Time
			for i,s:=range []string{wt,ht,vt}{t,err:=time.Parse(time.RFC3339Nano,s);if err!=nil||t.IsZero(){return errors.New("exact creation timestamps required")};timestamps[i]=t}
			op,err:=nativelifecycle.ConnectInstalledHerdr(cmd.Context(),os.Getenv("AGINCTUS_RESTRICTED_READ_CONFIG"),wg,hg,*project,*id,revision,workload,timestamps[0],timestamps[1],timestamps[2],bootstrap,detach)
			if op==""&&err!=nil{return err}
			return errors.Join(err,clioutput.WriteStructured(out,f,nativeHerdrConnectionDocument{TypeMeta: api.NewTypeMeta("NativeHerdrConnectionResult"), OperationID: op, Connected: err==nil&&!detach, Detached:err==nil&&detach}))
		}}
	cmd.Flags().BoolVar(&bootstrap,"bootstrap-identity",false,"Explicitly authorize initial identity creation on the verified retained volume")
	cmd.Flags().BoolVar(&detach,"detach-quiesced",false,"Detach and revoke one quiesced workload; refuses nonempty remote workspaces")
	cmd.Flags().StringVar(&workload,"workload","","Exact selected workload ID")
	cmd.Flags().StringVar(&revision,"expect","","Current accepted revision")
	cmd.Flags().StringVar(&wg,"host-grant","","Workload host grant")
	cmd.Flags().StringVar(&hg,"herdr-host-grant","","Herdr host grant")
	cmd.Flags().StringVar(&wt,"instance-created-at","","Workload creation timestamp")
	cmd.Flags().StringVar(&ht,"herdr-created-at","","Herdr creation timestamp")
	cmd.Flags().StringVar(&vt,"herdr-state-created-at","","Herdr retained state creation timestamp")
	for _,name:=range []string{"workload","expect","host-grant","herdr-host-grant","instance-created-at","herdr-created-at","herdr-state-created-at"}{_ = cmd.MarkFlagRequired(name)}
	state.AddCommand(cmd)
}

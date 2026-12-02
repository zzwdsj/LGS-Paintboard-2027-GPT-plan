package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"paintboard/internal/pb"
)

func schedByName(name string, ap pb.AdaptiveParams) pb.Scheduler {
	switch name {
	case "fifo":
		return pb.FIFO{}
	case "static":
		return pb.Static{}
	case "partitioned":
		return pb.Partitioned{}
	default:
		return &pb.Adaptive{P: ap}
	}
}

func runOne(scenario, attack, sched string, n int, dur time.Duration, seed int64, test bool, ap pb.AdaptiveParams, atkMul float64) *pb.RunResult {
	tgt, val, _ := pb.TargetByName(scenario)
	cfg := pb.ProdConfig()
	if test {
		cfg = pb.TestConfig()
	}
	s := schedByName(sched, ap)
	r := pb.Run(tgt, val, attack, n, s, int64(dur/time.Microsecond), seed, cfg, atkMul)
	r.Target = scenario
	return r
}

func csvHeader() {
	fmt.Printf("scenario,attack,sched,n,auc_w,fin_w,auc_u,fin_u,paints,wasted_pct,repairs,jumppx,patrols,atk_paints,atk_destroyed\n")
}

func printCSV(r *pb.RunResult) {
	waste := 0.0
	if r.Paints > 0 {
		waste = 100 * float64(r.Wasted) / float64(r.Paints)
	}
	fmt.Printf("%s,%s,%s,%d,%.5f,%.5f,%.5f,%.5f,%d,%.2f,%d,%d,%d,%d,%d\n",
		r.Target, r.Attack, r.Sched, r.N,
		r.AUCWeighted(), r.FinalWeighted(), r.AUCUnweighted(), r.FinalUnweighted(),
		r.Paints, waste, r.Repairs, r.JumpPx, r.Patrols, r.AtkPaints, r.AtkDestroyed)
}

func printOne(r *pb.RunResult) {
	waste := 0.0
	if r.Paints > 0 {
		waste = 100 * float64(r.Wasted) / float64(r.Paints)
	}
	fmt.Printf("scenario=%s attack=%s sched=%s N=%d dur=%s\n", r.Target, r.Attack, r.Sched, r.N, time.Duration(r.Samples[len(r.Samples)-1].T)*time.Microsecond)
	fmt.Printf("  weighted:    AUC=%.4f%%  final=%.4f%%\n", 100*r.AUCWeighted(), 100*r.FinalWeighted())
	fmt.Printf("  unweighted:  AUC=%.4f%%  final=%.4f%%\n", 100*r.AUCUnweighted(), 100*r.FinalUnweighted())
	fmt.Printf("  paints=%d wasted=%.1f%% repairs=%d jumps=%dpx patrols=%d\n", r.Paints, waste, r.Repairs, r.JumpPx, r.Patrols)
	aj := int64(0)
	if r.AtkPaints > 0 {
		aj = r.AtkJumpPx / r.AtkPaints
	}
	fmt.Printf("  attack discovered=%d repaired=%d atkPaints=%d atkDestroyed=%d atkJumpAvg=%d\n", r.DiscoveredWrong, r.RepairedWrong, r.AtkPaints, r.AtkDestroyed, aj)
}

func main() {
	var (
		scenario = flag.String("scenario", "logo", "target: logo|banner|gradient|checker")
		attack   = flag.String("attack", "none", "attack: none|vandals|blitz|edge|burst|mixed")
		sched    = flag.String("sched", "adaptive", "scheduler: adaptive|static|fifo")
		n        = flag.Int("n", 16, "number of paint tokens")
		dur      = flag.Duration("dur", 60*time.Minute, "simulated duration")
		seed     = flag.Int64("seed", 1, "rng seed")
		test     = flag.Bool("test", false, "use test-server timings")
		suite    = flag.String("suite", "", "run suite: fill|attack|all")
		csv      = flag.Bool("csv", false, "csv output")

		am  = flag.Float64("atkMul", 1, "attacker count multiplier")
		mj  = flag.Int("maxJump", 0, "fixed max repair jump px (0=auto, <0=unlimited)")
		mjk = flag.Float64("maxJumpK", 0, "auto jump cap K*sqrt(chunk area) (0=off)")
	)
	flag.Parse()

	atkMul := *am

	ap := pb.AdaptiveParams{MaxJump: *mj, MaxJumpK: *mjk}

	if *suite != "" {
		runSuite(*suite, *dur, *seed, *test, ap, atkMul)
		return
	}

	r := runOne(*scenario, *attack, *sched, *n, *dur, *seed, *test, ap, atkMul)
	if *csv {
		csvHeader()
		printCSV(r)
	} else {
		printOne(r)
	}
}

func runSuite(suite string, dur time.Duration, seed int64, test bool, ap pb.AdaptiveParams, atkMul float64) {
	type combo struct{ sc, atk string }
	var combos []combo
	if suite == "fill" || suite == "all" {
		for _, sc := range []string{"logo", "banner", "gradient", "checker"} {
			combos = append(combos, combo{sc, "none"})
		}
	}
	if suite == "attack" || suite == "all" {
		for _, atk := range []string{"none", "vandals", "blitz", "edge", "burst", "mixed"} {
			combos = append(combos, combo{"logo", atk})
		}
	}
	if suite == "quick" {
		combos = []combo{{"logo", "none"}, {"logo", "blitz"}, {"gradient", "none"}}
	}

	ns := []int{1, 4, 16, 64, 256}
	if suite == "attack" {
		ns = []int{16, 64, 256}
	}
	scheds := []string{"fifo", "static", "partitioned", "adaptive"}

	csvHeader()
	for _, c := range combos {
		for _, n := range ns {
			for _, sch := range scheds {
				r := runOne(c.sc, c.atk, sch, n, dur, seed, test, ap, atkMul)
				printCSV(r)
			}
		}
	}
	_ = strings.TrimSpace
	_ = os.Stdout
}

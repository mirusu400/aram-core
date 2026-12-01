package skvm_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	skloader "github.com/mirusu400/aram-core/loader/skvm"
	shared "github.com/mirusu400/aram-core/runtime"
	"github.com/mirusu400/aram-core/skvm"
)

// Load only a hash-matched package from the configured local corpus.
func rankingPackage(t *testing.T, size int64, digest string) []byte {
	t.Helper()
	root := os.Getenv("ARAM_TEST_DATA")
	if root == "" {
		t.Skip("ARAM_TEST_DATA is not set")
	}
	var data []byte
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".zip" {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() != size {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) == digest {
			data = b
			return fs.SkipAll
		}
		return nil
	})
	check(t, err)
	if data == nil {
		t.Skipf("reference package %s not present", digest[:12])
	}
	return data
}

func TestReferenceWelusiaRankingClient(t *testing.T) {
	data := rankingPackage(t, 835229, "d1b55085bddc0829201fbad43bd6072f5b0fb9b7dd805eca147422867f1a35b2")
	pkg, err := skloader.Inspect(data)
	check(t, err)
	classes := make(map[string][]byte, len(pkg.Classes))
	for name, class := range pkg.Classes {
		classes[name] = class.Data
	}
	ctx := context.Background()
	// Two independent machines submit to one board; the second VM's guest
	// table must include the first VM's faster record.
	var board []shared.RankingEntry
	exchange := func(method, url string, form []byte) (int32, []byte) {
		var response []byte
		var status int32
		board, response, status = shared.ResolveRankingRequest(board, method, url, form)
		return status, response
	}
	for i, number := range []string{"012345678", "023456789"} {
		vm, err := skvm.New(classes)
		check(t, err)
		properties := maps.Clone(pkg.Descriptor.Raw)
		properties["m.MIN"] = number
		vm.SetProperties(properties)
		vm.SetResources(pkg.Resources)
		vm.Services().RankingExchange = exchange
		client := vm.NewObject("bm", nil)
		_, _, err = vm.InvokeVirtual(ctx, client, "<init>", "()V")
		check(t, err)
		game := skvm.ReferenceValue(vm.NewString("welusia"))
		order := skvm.ReferenceValue(vm.NewString("a"))
		result, _, err := vm.InvokeVirtual(ctx, client, "a", "(Ljava/lang/String;JLjava/lang/String;)Z", game, skvm.LongValue(2700+int64(i)), order)
		check(t, err)
		if result != skvm.IntValue(1) {
			t.Fatalf("guest score submission returned %v", result)
		}
		result, _, err = vm.InvokeVirtual(ctx, client, "a", "(Ljava/lang/String;Ljava/lang/String;I)Z", game, order, skvm.IntValue(5))
		check(t, err)
		if result != skvm.IntValue(1) {
			t.Fatalf("guest ranking parser returned %v", result)
		}
		object, _ := vm.Object(client)
		topRef, err := object.Fields["bm\x00a\x00[[Ljava/lang/String;"].Reference()
		check(t, err)
		top, ok := vm.Object(topRef)
		if !ok || top.Array == nil || len(top.Array.Elements) != i+1 {
			t.Fatal("guest top table missing submitted players")
		}
		rowRef, err := top.Array.Elements[0].Reference()
		check(t, err)
		row, ok := vm.Object(rowRef)
		if !ok || row.Array == nil || len(row.Array.Elements) != 3 {
			t.Fatal("invalid top row in guest")
		}
		for j, want := range []string{"1", "01112345678", "2700"} {
			ref, err := row.Array.Elements[j].Reference()
			check(t, err)
			got, err := vm.String(ref)
			check(t, err)
			if got != want {
				t.Fatalf("guest top row field %d = %q, want %q", j, got, want)
			}
		}
	}
}

func TestReferencePristonRankingClient(t *testing.T) {
	data := rankingPackage(t, 210553, "4503f7e3a82532e2faa0785184c68a3eec229ca75c3e9f8f47843242804a6646")
	// This distribution lacks a WMR. Exercise its original protocol class
	// directly, without changing the package loader's eligibility checks.
	outer, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	check(t, err)
	jarData, err := fs.ReadFile(outer, "3500406052.jar")
	check(t, err)
	jar, err := zip.NewReader(bytes.NewReader(jarData), int64(len(jarData)))
	check(t, err)
	const class = "com/softenter/p_te/Report"
	bytecode, err := fs.ReadFile(jar, class+".class")
	check(t, err)
	vm, err := skvm.New(map[string][]byte{class: bytecode})
	check(t, err)
	client := vm.NewObject(class, nil)
	ctx := context.Background()
	_, _, err = vm.InvokeVirtual(ctx, client, "<init>", "()V")
	check(t, err)
	var args []skvm.Value
	for _, s := range []string{"01100000000", "1", "500", "synthetic"} {
		args = append(args, skvm.ReferenceValue(vm.NewString(s)))
	}
	result, _, err := vm.InvokeVirtual(ctx, client, "dbConNgetRank", "(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;)Z", args...)
	check(t, err)
	if result != skvm.IntValue(1) {
		t.Fatalf("guest report returned %v", result)
	}
	result, _, err = vm.InvokeVirtual(ctx, client, "getResult", "()Ljava/lang/String;")
	check(t, err)
	ref, err := result.Reference()
	check(t, err)
	rank, err := vm.String(ref)
	check(t, err)
	if rank != "00001" {
		t.Fatalf("guest rank = %q", rank)
	}
}

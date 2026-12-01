package main

import (
 "context"
 "errors"
 "sync"
 "sync/atomic"
 "testing"
 "time"
)
func TestCircuitBreakerOpensAndRecovers(t *testing.T){b:=NewCircuitBreaker(2,20*time.Millisecond);fail:=func()error{return errors.New("down")};_=b.Execute(fail);_=b.Execute(fail);if err:=b.Execute(func()error{return nil});err!=ErrCircuitOpen{t.Fatalf("want open error, got %v",err)};time.Sleep(25*time.Millisecond);if err:=b.Execute(func()error{return nil});err!=nil{t.Fatalf("expected recovery, got %v",err)}}
func TestNewAppNormalizesConcurrency(t *testing.T){a:=NewApp(0);defer a.Close();if cap(a.sem)!=1{t.Fatalf("expected capacity 1, got %d",cap(a.sem))}}
func TestAppCloseStopsHealthChecks(t *testing.T){
 a:=NewApp(0)
 done:=a.healthDone
 a.Close()
 select {
 case <-done:
 case <-time.After(time.Second):
  t.Fatal("health-check goroutine did not stop after app close")
 }
}


func TestCircuitBreakerAllowsOnlyOneHalfOpenProbe(t *testing.T) {
	breaker := NewCircuitBreaker(1, 20*time.Millisecond)
	if err := breaker.Execute(func() error { return errors.New("down") }); err == nil {
		t.Fatal("expected initial downstream failure")
	}
	time.Sleep(25 * time.Millisecond)

	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	probeDone := make(chan error, 1)
	go func() {
		probeDone <- breaker.Execute(func() error {
			close(probeStarted)
			<-releaseProbe
			return nil
		})
	}()
	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("half-open probe did not start")
	}

	const contenders = 20
	var rejected atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := breaker.Execute(func() error {
				t.Error("concurrent request must not run during half-open probe")
				return nil
			}); err == ErrCircuitOpen {
				rejected.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := rejected.Load(); got != contenders {
		t.Fatalf("expected %d requests rejected during half-open probe, got %d", contenders, got)
	}

	close(releaseProbe)
	select {
	case err := <-probeDone:
		if err != nil {
			t.Fatalf("half-open recovery probe failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("half-open probe did not finish")
	}
	if err := breaker.Execute(func() error { return nil }); err != nil {
		t.Fatalf("breaker should be closed after successful probe: %v", err)
	}
}

func TestCircuitBreakerDoesNotCountClientCancellation(t *testing.T) {
	breaker := NewCircuitBreaker(1, time.Second)
	err := breaker.Execute(func() error { return context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if breaker.failures != 0 || !breaker.openUntil.IsZero() {
		t.Fatalf("client cancellation must not open breaker: failures=%d openUntil=%v", breaker.failures, breaker.openUntil)
	}
}

func TestCircuitBreakerCanceledHalfOpenProbeCanRetry(t *testing.T) {
	breaker := NewCircuitBreaker(1, 20*time.Millisecond)
	_ = breaker.Execute(func() error { return errors.New("down") })
	time.Sleep(25 * time.Millisecond)

	err := breaker.Execute(func() error { return context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled probe, got %v", err)
	}
	if breaker.halfOpenProbeInFly {
		t.Fatal("canceled probe must release half-open probe slot")
	}

	called := false
	err = breaker.Execute(func() error {
		called = true
		return nil
	})
	if err != nil || !called {
		t.Fatalf("expected next request to retry half-open probe, called=%v err=%v", called, err)
	}
}


func TestCircuitBreakerExecuteContextIgnoresCallerDeadline(t *testing.T) {
	breaker := NewCircuitBreaker(1, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	err := breaker.ExecuteContext(ctx, func() error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller cancellation, got %v", err)
	}
	if breaker.failures != 0 || !breaker.openUntil.IsZero() {
		t.Fatalf("caller cancellation must not open breaker: failures=%d openUntil=%v", breaker.failures, breaker.openUntil)
	}
}


func TestCircuitBreakerLateSuccessCannotCloseNewOpenState(t *testing.T) {
	breaker := NewCircuitBreaker(1, time.Second)
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	slowDone := make(chan error, 1)

	go func() {
		slowDone <- breaker.Execute(func() error {
			close(slowStarted)
			<-releaseSlow
			return nil
		})
	}()
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		t.Fatal("slow request did not start")
	}

	if err := breaker.Execute(func() error { return errors.New("down") }); err == nil {
		t.Fatal("expected failure to open breaker")
	}
	close(releaseSlow)
	select {
	case err := <-slowDone:
		if err != nil {
			t.Fatalf("late successful request returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("slow request did not finish")
	}

	if breaker.openUntil.IsZero() || time.Now().After(breaker.openUntil) {
		t.Fatal("late success from pre-open request must not close the breaker")
	}
}

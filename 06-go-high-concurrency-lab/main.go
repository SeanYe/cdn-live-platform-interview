package main

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "log"
 "net/http"
 "os"
 "os/signal"
 "strconv"
 "sync/atomic"
 "syscall"
 "time"
)

type Metrics struct {
 Requests atomic.Int64
 InFlight atomic.Int64
 Rejected atomic.Int64
 Failures atomic.Int64
}
type App struct {
 sem chan struct{}
 metrics *Metrics
 client *http.Client
 breaker *CircuitBreaker
 cdn *CDNProxy
 healthCancel context.CancelFunc
 healthDone <-chan struct{}
}
func NewApp(limit int) *App {
 if limit < 1 { limit = 1 }
 pool,err:=NewOriginPool(os.Getenv("ORIGINS"))
 if err!=nil { log.Printf("invalid ORIGINS, using local default: %v",err); pool,_=NewOriginPool("") }
 healthCtx,healthCancel:=context.WithCancel(context.Background())
 healthDone:=pool.StartHealthChecks(healthCtx,5*time.Second)
 return &App{sem:make(chan struct{},limit),metrics:&Metrics{},client:&http.Client{Timeout:2*time.Second},breaker:NewCircuitBreaker(5,10*time.Second),cdn:NewCDNProxy(pool,5*time.Second),healthCancel:healthCancel,healthDone:healthDone}
}
func (a *App) Close() {
 if a.healthCancel!=nil { a.healthCancel() }
 if a.healthDone!=nil { <-a.healthDone }
}
func (a *App) routes() http.Handler {
 mux:=http.NewServeMux()
 mux.HandleFunc("GET /health",func(w http.ResponseWriter,_ *http.Request){writeJSON(w,200,map[string]string{"status":"ok"})})
 mux.HandleFunc("GET /metrics",a.metricsHandler)
 mux.HandleFunc("GET /work",a.workHandler)
 mux.HandleFunc("GET /proxy",a.proxyHandler)
 mux.Handle("/cdn/",a.cdn)
 mux.HandleFunc("GET /origin-health",func(w http.ResponseWriter,_ *http.Request){
  states:=make([]map[string]any,0,len(a.cdn.pool.items));for _,o:=range a.cdn.pool.items{states=append(states,map[string]any{"origin":o.target.String(),"healthy":o.healthy.Load()})};writeJSON(w,200,states)
 })
 mux.HandleFunc("GET /downstream",func(w http.ResponseWriter,r *http.Request){
  delay,_:=strconv.Atoi(r.URL.Query().Get("delay_ms")); if delay<0 {delay=0}; if delay>5000 {delay=5000}
  select {case <-time.After(time.Duration(delay)*time.Millisecond):writeJSON(w,200,map[string]string{"source":"mock-downstream"});case <-r.Context().Done():return}
 })
 return requestMetrics(a.metrics,mux)
}
func (a *App) workHandler(w http.ResponseWriter,r *http.Request) {
 select {
 case a.sem<-struct{}{}: defer func(){<-a.sem}()
 case <-r.Context().Done():return
 default: a.metrics.Rejected.Add(1); http.Error(w,"busy: concurrency limit reached",429); return
 }
 a.metrics.InFlight.Add(1); defer a.metrics.InFlight.Add(-1)
 delay,_:=strconv.Atoi(r.URL.Query().Get("delay_ms")); if delay<0 {delay=0}; if delay>10000 {delay=10000}
 select {case <-time.After(time.Duration(delay)*time.Millisecond):writeJSON(w,200,map[string]any{"result":"completed","delay_ms":delay});case <-r.Context().Done():return}
}
func (a *App) proxyHandler(w http.ResponseWriter,r *http.Request) {
 err:=a.breaker.ExecuteContext(r.Context(), func()error{
  var last error
  for attempt:=0;attempt<2;attempt++ {
   ctx,cancel:=context.WithTimeout(r.Context(),1200*time.Millisecond)
   req,err:=http.NewRequestWithContext(ctx,http.MethodGet,"http://127.0.0.1:"+serverPort()+"/downstream?delay_ms="+r.URL.Query().Get("delay_ms"),nil)
   if err!=nil {cancel();return err}
   resp,err:=a.client.Do(req)
   if err==nil {resp.Body.Close();cancel();if resp.StatusCode>=500 {last=fmt.Errorf("downstream status: %d",resp.StatusCode)} else {return nil}} else {cancel();last=err}
   if r.Context().Err()!=nil {return r.Context().Err()}
   time.Sleep(time.Duration(attempt+1)*50*time.Millisecond)
  }
  return last
 })
 if err!=nil {a.metrics.Failures.Add(1);status:=502;if errors.Is(err,ErrCircuitOpen){status=503};http.Error(w,err.Error(),status);return}
 writeJSON(w,200,map[string]string{"result":"proxy_ok"})
}
func serverPort()string{p:=os.Getenv("PORT");if p==""{return "8080"};return p}
func (a *App) metricsHandler(w http.ResponseWriter,_ *http.Request){
 writeJSON(w,200,map[string]int64{"requests_total":a.metrics.Requests.Load(),"in_flight":a.metrics.InFlight.Load(),"rejected_total":a.metrics.Rejected.Load(),"failures_total":a.metrics.Failures.Load()})
}
func requestMetrics(m *Metrics,next http.Handler)http.Handler{return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){m.Requests.Add(1);next.ServeHTTP(w,r)})}
func writeJSON(w http.ResponseWriter,status int,v any){w.Header().Set("Content-Type","application/json");w.WriteHeader(status);_=json.NewEncoder(w).Encode(v)}
func main(){
 port:=serverPort();app:=NewApp(64)
 srv:=&http.Server{Addr:":"+port,Handler:app.routes(),ReadHeaderTimeout:5*time.Second,ReadTimeout:10*time.Second,// WriteTimeout is intentionally unset: CDN responses may be long-lived streams or large downloads.
  WriteTimeout:0,IdleTimeout:60*time.Second}
 go func(){log.Printf("listening on :%s",port);if err:=srv.ListenAndServe();err!=nil&&err!=http.ErrServerClosed{log.Fatal(err)}}()
 stop:=make(chan os.Signal,1);signal.Notify(stop,syscall.SIGINT,syscall.SIGTERM);<-stop
 app.Close()
 ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second);defer cancel()
 if err:=srv.Shutdown(ctx);err!=nil{log.Printf("graceful shutdown: %v",err);_=srv.Close()}
}
